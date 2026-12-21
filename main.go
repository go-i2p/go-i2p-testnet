package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"go-i2p-testnet/lib/docker_control"
	"go-i2p-testnet/lib/floodfill"
	goi2pnode "go-i2p-testnet/lib/go-i2p"
	"go-i2p-testnet/lib/i2pd"
	i2pjava "go-i2p-testnet/lib/i2pjava"
	"go-i2p-testnet/lib/monitor"
	"go-i2p-testnet/lib/monitor/dashboard"
	"go-i2p-testnet/lib/monitor/i2pcontrol"
	"go-i2p-testnet/lib/monitor/topology"
	"go-i2p-testnet/lib/monitor/web"
	"go-i2p-testnet/lib/utils/logger"

	"github.com/chzyer/readline"
	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/api/types/volume"
	"github.com/docker/docker/client"
	"github.com/go-i2p/common/base64"
	"github.com/go-i2p/common/router_info"
)

// Router describes a router node participating in the testnet.
type Router struct {
	ID          int
	Type        string // "i2pd" | "goi2p" | "i2pjava"
	Name        string // container name, e.g. "router-i2pd-1"
	ContainerID string
	VolumeName  string
	IP          string
	Floodfill   bool // configured floodfill mode (what the testnet wrote)
}

var (
	running = false
	// Track created routers, containers and volumes for cleanup
	routers             []Router
	createdContainers   []string
	createdVolumes      []string
	sharedVolumeName    string
	nextRouterIDCounter int
	mu                  sync.Mutex // To protect access to the slices
	log                 = logger.GetTestnetLogger()
	logMgr              *monitor.LogManager

	// Dashboard state: one embedded web server polling every router's
	// I2PControl interface. Started with "start", stopped with "stop"/"exit".
	i2pControlPassword      string
	dashPoller              *web.Poller
	dashTopology            *dashboard.TopologyService
	dashCollector           *dashboard.Collector
	dashTunnels             *tunnelService
	dashCancel              context.CancelFunc
	dashBindAddr            = "127.0.0.1:8765"
	dashInsecureTLS         = false
	dashDisabled            = false
	dashPollInterval        = 5 * time.Second
	dashHistorySamples      = web.HistorySamples
	dashRecorder            *web.Recorder
	dashSessionID           string
	dashTopologyInferredCap = topology.DefaultMaxInferredPerRouter
	dashForceLayout         bool
)

// cliRouters snapshots the in-memory router list for the dashboard. Callers
// must not hold mu.
func cliRouters() []dashboard.Router {
	mu.Lock()
	defer mu.Unlock()
	out := make([]dashboard.Router, 0, len(routers))
	for _, r := range routers {
		out = append(out, dashboard.Router{
			Name:        r.Name,
			Impl:        r.Type,
			IP:          r.IP,
			ContainerID: r.ContainerID,
			Floodfill:   r.Floodfill,
		})
	}
	return out
}

// startDashboard boots the poller + web server. It is called from "start"
// (unless disabled) and from the standalone dashboard subcommand.
func startDashboard(cli *client.Client, ctx context.Context, dockerDiscovery bool) error {
	if dashPoller != nil {
		return nil // already running
	}
	resolver := dashboard.NewResolver(cli)
	var src *dashboard.Source
	if dockerDiscovery {
		src = dashboard.NewSource(dashboard.RoutersFromDocker(cli, NETWORK), resolver, i2pControlPassword, dashInsecureTLS)
	} else {
		src = dashboard.NewSource(cliRouters, resolver, i2pControlPassword, dashInsecureTLS)
	}
	if dashInsecureTLS {
		fmt.Println("WARNING: dashboard TLS verification is DISABLED (-insecure-tls). Router certs are not checked.")
		log.Warn("dashboard running with TLS verification disabled")
	}
	// Enrich I2PControl samples with i2pd webconsole data (tunnel counts)
	// that I2PControl does not serve. The same collector is reused by the
	// topology service.
	dashCollector = dashboard.NewCollector(cli)
	dashPoller = web.NewPollerWithHistory(dashPollInterval, dashPollInterval, src.Targets,
		func(ctx context.Context, st *web.RouterStatus, sample *i2pcontrol.Sample) {
			if st.Impl != dashboard.ImplI2PD {
				return
			}
			in, out := dashCollector.WebconsoleTunnels(ctx, st)
			if in != nil {
				sample.TunnelsInbound = in
			}
			if out != nil {
				sample.TunnelsOutbound = out
			}
		}, dashHistorySamples)

	// Phase 2: record the session to JSONL under logs/sessions/ and load
	// any previously recorded history for the same session so the charts
	// continue across restarts. The session ID is derived from the start
	// time; -session-id overrides it to resume a specific session.
	if dashSessionID == "" {
		dashSessionID = web.NewSessionID(time.Now())
	}
	rec, err := web.OpenSessionRecorder(web.SessionDir, dashSessionID, runMetadata(cli, ctx))
	if err != nil {
		log.WithError(err).Warn("session recording disabled: cannot open session file")
	} else {
		dashRecorder = rec
		dashPoller.AttachRecorder(rec)
		fmt.Printf("Session recording: %s (history at /history)\n", rec.Path())
	}
	dashPoller.Start(ctx)

	// Topology is rebuilt on its own cadence from live router data, so the
	// page never blocks on container execs. See dashboard.TopologyService.
	dashTopology = dashboard.NewTopologyService(cli, dashPoller)
	dashTopology.SetMaxInferred(dashTopologyInferredCap)
	dashTopology.Start(ctx)

	// Per-tunnel rows are scraped on their own slower cadence (like
	// topology): each refresh costs one container exec per i2pd router.
	dashTunnels = newTunnelService(cli, dashPoller)
	dashTunnels.Start(ctx)

	srv, err := web.NewServer(web.ServerConfig{
		BindAddr:     dashBindAddr,
		Poller:       dashPoller,
		PollInterval: dashPollInterval,
		Topology:     dashTopology.Graph,
		Tunnels:      dashTunnels.Rows,
		Sessions:     dashTopology.Sessions,
		// Phase 2: the /history page replays recorded sessions.
		SessionDir:  web.SessionDir,
		ForceLayout: dashForceLayout,
		// The event timeline reads the tail of the captured log files on
		// each page render; logMgr is nil in standalone dashboard mode.
		Events: func() []web.Event {
			if logMgr == nil {
				return nil
			}
			return web.ReadEvents(logMgr.LogDir(), web.EventLimit)
		},
		// Explain a router we cannot observe from its own captured log, which
		// is a channel independent of I2PControl. logMgr is nil in standalone
		// dashboard mode, and Diagnose handles that by saying nothing.
		Diagnose: func(name string) string {
			if logMgr == nil {
				return ""
			}
			return logMgr.Diagnose(name)
		},
	})
	if err != nil {
		return err
	}
	dashCtx, cancel := context.WithCancel(context.Background())
	dashCancel = cancel
	go func() {
		if err := srv.Serve(dashCtx); err != nil {
			log.WithError(err).Error("dashboard server stopped with error")
		}
	}()
	fmt.Printf("Dashboard: http://%s/ (I2PControl password from %s or logs/%s)\n",
		dashBindAddr, dashboard.EnvPassword, dashboard.PasswordFileName)
	return nil
}

func stopDashboard() {
	if dashCancel != nil {
		dashCancel()
		dashCancel = nil
	}
	if dashTopology != nil {
		dashTopology.Stop()
		dashTopology = nil
	}
	if dashTunnels != nil {
		dashTunnels.Stop()
		dashTunnels = nil
	}
	if dashPoller != nil {
		dashPoller.Stop()
		dashPoller = nil
	}
	if dashRecorder != nil {
		dashRecorder.Close()
		dashRecorder = nil
	}
}

// runMetadata collects the run metadata recorded with each session: the
// go-i2p and i2pd image IDs (so a FINDINGS.md-style report can cite exactly
// what was running) and the router counts. Every field is best-effort — a
// failure here must never stop the dashboard.
func runMetadata(cli *client.Client, ctx context.Context) map[string]string {
	meta := map[string]string{}
	for _, node := range []docker_control.NodeType{docker_control.GoI2PNode, docker_control.I2PDNode} {
		insp, err := cli.ImageInspect(ctx, node.ImageName)
		if err != nil || insp.ID == "" {
			continue
		}
		// Image IDs look like "sha256:<hex>"; keep the digest only.
		if _, digest, ok := strings.Cut(insp.ID, ":"); ok {
			meta[node.ImageName+".image"] = digest
		} else {
			meta[node.ImageName+".image"] = insp.ID
		}
	}
	mu.Lock()
	i2pdCount, goi2pCount := 0, 0
	for _, r := range routers {
		switch r.Type {
		case dashboard.ImplI2PD:
			i2pdCount++
		case dashboard.ImplGoI2P:
			goi2pCount++
		}
	}
	mu.Unlock()
	meta["routers.i2pd"] = strconv.Itoa(i2pdCount)
	meta["routers.goi2p"] = strconv.Itoa(goi2pCount)
	return meta
}

var completer = readline.NewPrefixCompleter(
	readline.PcItem("help"),
	readline.PcItem("start"),
	readline.PcItem("stop"),
	readline.PcItem("dashboard"),
	readline.PcItem("status"),
	readline.PcItem("usage"),
	readline.PcItem("build"),
	readline.PcItem("rebuild"),
	readline.PcItem("remove_images"),
	readline.PcItem("add",
		readline.PcItem("goi2p_router",
			readline.PcItem("on"),
			readline.PcItem("off"),
		),
		readline.PcItem("i2pd_router",
			readline.PcItem("on"),
			readline.PcItem("off"),
		),
		readline.PcItem("i2pjava_router",
			readline.PcItem("on"),
			readline.PcItem("off"),
		),
	),
	readline.PcItem("sync"),
	readline.PcItem("sync_shared"),
	readline.PcItem("sync_netdb"),
	readline.PcItem("verify_netdb"),
	readline.PcItem("peers"),
	readline.PcItem("logs",
		readline.PcItem("all"),
		readline.PcItemDynamic(func(string) []string {
			if logMgr == nil {
				return nil
			}
			return logMgr.Names()
		}),
	),
	readline.PcItem("run"),
	readline.PcItem("exit"),
)

const (
	NETWORK = "go-i2p-testnet"
)

// cleanup removes all created Docker resources: containers, volumes, and network.
func cleanup(cli *client.Client, ctx context.Context, createdContainers, createdVolumes []string, networkName string) {
	log.WithField("networkName", networkName).Debug("Starting cleanup of Docker resources")

	// Remove containers
	for _, containerID := range createdContainers {
		log.WithField("containerID", containerID).Debug("Attempting to stop container")
		// Attempt to stop the container
		timeout := 10 // seconds
		err := cli.ContainerStop(ctx, containerID, container.StopOptions{Timeout: &timeout})
		if err != nil {
			log.WithFields(map[string]interface{}{
				"containerID": containerID,
				"error":       err,
			}).Error("Failed to stop container")
		}

		// Attempt to remove the container
		log.WithField("containerID", containerID).Debug("Attempting to remove container")
		removeOptions := container.RemoveOptions{Force: true}
		err = cli.ContainerRemove(ctx, containerID, removeOptions)
		if err != nil {
			log.WithFields(map[string]interface{}{
				"containerID": containerID,
				"error":       err,
			}).Error("Failed to remove container")
		} else {
			log.WithField("containerID", containerID).Debug("Successfully removed container")
		}
	}

	// Remove volumes
	for _, volumeName := range createdVolumes {
		log.WithField("volumeName", volumeName).Debug("Attempting to remove volume")
		err := cli.VolumeRemove(ctx, volumeName, true)
		if err != nil {
			log.WithFields(map[string]interface{}{
				"volumeName": volumeName,
				"error":      err,
			}).Error("Failed to remove volume")
		} else {
			log.WithField("volumeName", volumeName).Debug("Successfully removed volume")
		}
	}

	// Remove network
	log.WithField("networkName", networkName).Debug("Attempting to remove network")
	err := cli.NetworkRemove(ctx, networkName)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"networkName": networkName,
			"error":       err,
		}).Error("Failed to remove network")
	} else {
		log.WithField("networkName", networkName).Debug("Successfully removed network")
	}
}

// nextRouterID returns a monotonically increasing router ID. Deriving the ID
// from len(routers) would reuse an ID (and its volume name) after a failed
// add, so a counter is used instead. Callers must hold mu.
func nextRouterID() int {
	nextRouterIDCounter++
	return nextRouterIDCounter
}

// addCreated is the single tracking point for a fully-created router. The
// config volume is tracked separately (trackVolume) at the moment it is
// created, so a router add that fails after the volume exists still has the
// volume cleaned up. Callers must hold mu.
func addCreated(r Router) {
	log.WithFields(map[string]interface{}{
		"name":        r.Name,
		"containerID": r.ContainerID,
		"volumeID":    r.VolumeName,
	}).Debug("Tracking new router")
	routers = append(routers, r)
	createdContainers = append(createdContainers, r.ContainerID)
}

// trackVolume records a created volume for cleanup. Callers must hold mu and
// call it as soon as the volume exists, before any later step that can fail.
func trackVolume(volumeName string) {
	if volumeName == "" {
		return
	}
	createdVolumes = append(createdVolumes, volumeName)
}

// start brings up the testnet's shared Docker resources (network + shared
// volume). It returns an error rather than calling log.Fatalf so the caller
// keeps control: a fatal exit here would skip the deferred cleanup and orphan
// the network that was just created. On a partial failure the resources that
// were created are tracked for cleanup and running is left false.
func start(cli *client.Client, ctx context.Context) error {
	log.Debug("Starting testnet initialization")
	// Refuse to start on top of leftover state from a prior run: Docker's
	// VolumeCreate silently reuses an existing volume name, so a stale
	// network/volume/container would be remounted and the "fresh run"
	// assumption (and any netDb evidence) would be quietly invalidated.
	stale, err := docker_control.StaleTestnetState(cli, ctx, NETWORK)
	if err != nil {
		log.WithError(err).Warn("stale-state check failed; continuing without it")
	} else if len(stale) > 0 {
		return fmt.Errorf("leftover state from a previous run found (%s); remove it with `docker rm -f`/`docker volume rm`/`docker network rm %s` (or `docker system prune` for volumes) and start again",
			strings.Join(stale, ", "), NETWORK)
	}
	// Create Docker network
	networkName := NETWORK
	log.WithField("networkName", networkName).Debug("Creating Docker network")
	networkID, err := docker_control.CreateDockerNetwork(cli, ctx, networkName)
	if err != nil {
		log.WithError(err).Error("Failed to create Docker network")
		return fmt.Errorf("creating Docker network: %w", err)
	}
	log.WithFields(map[string]interface{}{
		"networkName": networkName,
		"networkID":   networkID,
	}).Debug("Successfully created network")

	// Create shared volume
	log.Debug("Creating shared volume")
	sharedVolumeName, err = docker_control.CreateSharedVolume(cli, ctx)
	if err != nil {
		log.WithError(err).Error("error creating shared volume")
		// The network was created but the volume was not. Remove the network
		// now (running is still false, so the caller's deferred cleanup would
		// otherwise skip it and orphan the network). Best-effort: log any
		// removal failure but still return the volume error, which is the
		// actionable one.
		if rmErr := cli.NetworkRemove(ctx, networkName); rmErr != nil {
			log.WithError(rmErr).Error("failed to remove network after shared-volume failure")
		}
		return fmt.Errorf("creating shared volume: %w", err)
	}
	mu.Lock()
	createdVolumes = append(createdVolumes, sharedVolumeName)
	running = true
	mu.Unlock()
	log.WithField("volumeName", sharedVolumeName).Debug("Successfully created shared volume")
	return nil
}

func status(cli *client.Client, ctx context.Context) {
	log.Debug("Fetching status of router containers")

	// List all containers (both running and stopped)
	containerListOptions := container.ListOptions{
		All: true,
	}
	containers, err := cli.ContainerList(ctx, containerListOptions)
	if err != nil {
		log.WithError(err).Error("Failed to list Docker containers")
		fmt.Println("Error: failed to list Docker containers:", err)
		return
	}

	// Filter containers whose names start with "router"
	fmt.Println("Current router containers:")
	found := false
	for _, _container := range containers {
		for _, name := range _container.Names {
			// Docker prepends "/" to _container names
			if strings.HasPrefix(name, "/router") {
				found = true
				fmt.Printf("Container ID: %s, Name: %s, Image: %s, Status: %s\n",
					_container.ID[:12], name[1:], _container.Image, _container.Status)
			}
		}
	}
	if !found {
		fmt.Println("No router containers are running.")
	}
}

func usage(cli *client.Client, ctx context.Context) {
	log.Debug("Fetching usage statistics for router containers")

	// List all containers
	containers, err := cli.ContainerList(ctx, container.ListOptions{All: true})
	if err != nil {
		log.WithError(err).Error("Failed to list Docker containers")
		fmt.Println("Error: failed to list Docker containers:", err)
		return
	}

	found := false
	fmt.Println("\nRouter Container Usage Statistics:")
	fmt.Printf("%-20s %-20s %-20s %-10s\n", "NAME", "MEMORY USAGE (MB)", "MEMORY LIMIT (MB)", "CPU %")
	fmt.Println(strings.Repeat("-", 75))

	for _, c := range containers {
		// Filter for router containers
		for _, name := range c.Names {
			if strings.HasPrefix(name, "/router") {
				found = true

				// Get container stats
				stats, err := cli.ContainerStats(ctx, c.ID, false)
				if err != nil {
					log.WithFields(map[string]interface{}{
						"containerID": c.ID,
						"error":       err,
					}).Error("Failed to get container stats")
					continue
				}

				// Decode stats
				var v *container.StatsResponse
				decoder := json.NewDecoder(stats.Body)
				err = decoder.Decode(&v)
				stats.Body.Close()

				if err != nil {
					log.WithError(err).Error("Failed to decode container stats")
					continue
				}
				if v == nil {
					log.WithField("containerID", c.ID).Error("Empty container stats response")
					continue
				}

				// Calculate memory usage in MB
				memUsageMB := float64(v.MemoryStats.Usage) / 1024 / 1024 // Convert to MB
				memLimitMB := float64(v.MemoryStats.Limit) / 1024 / 1024 // Convert to MB

				// Calculate CPU percentage
				cpuDelta := float64(v.CPUStats.CPUUsage.TotalUsage) - float64(v.PreCPUStats.CPUUsage.TotalUsage)
				systemDelta := float64(v.CPUStats.SystemUsage) - float64(v.PreCPUStats.SystemUsage)
				cpuPercent := 0.0
				if systemDelta > 0 && cpuDelta > 0 {
					cpuPercent = (cpuDelta / systemDelta) * float64(len(v.CPUStats.CPUUsage.PercpuUsage)) * 100
				}

				fmt.Printf("%-20s %-20.2f %-20.2f %-10.2f\n",
					strings.TrimPrefix(name, "/"),
					memUsageMB,
					memLimitMB,
					cpuPercent)
			}
		}
	}

	if !found {
		fmt.Println("No router containers found.")
	}
}

// resolveFloodfillMode decides whether the router named by an `add` command
// runs as a floodfill. An explicit third token (e.g. `add i2pd_router on`)
// wins; otherwise the global TESTNET_FLOODFILL default applies (off when
// unset). A malformed explicit token is an error so the operator learns the
// typo before any container is created.
func resolveFloodfillMode(parts []string) (bool, error) {
	if len(parts) >= 3 {
		on, err := floodfill.Parse(parts[2])
		if err != nil {
			return false, fmt.Errorf("invalid floodfill mode %q: %v (want on/off)", parts[2], err)
		}
		return on, nil
	}
	return floodfill.Default(), nil
}

func addGOI2PRouter(cli *client.Client, ctx context.Context, floodfillMode bool) error {
	mu.Lock()
	defer mu.Unlock()
	routerID := nextRouterID()

	log.WithField("routerID", routerID).Debug("Adding new go-i2p router")

	// Calculate next IP
	incr := routerID + 1
	if incr > 255 {
		log.Error("Maximum number of nodes reached (254)")
		return fmt.Errorf("too many nodes! (254)")
	}
	nextIP := fmt.Sprintf("172.28.0.%d", incr)

	log.WithFields(map[string]interface{}{
		"routerID": routerID,
		"ip":       nextIP,
	}).Debug("Generating router configuration")

	configData := goi2pnode.GenerateRouterConfig(routerID, nextIP, i2pControlPassword, floodfillMode)

	// Create the container
	log.Debug("Creating router container")
	containerID, volumeID, err := goi2pnode.CreateRouterContainer(cli, ctx, routerID, nextIP, NETWORK, configData, floodfillMode)
	// Track the config volume as soon as it exists, even if the container
	// step failed partway: CreateRouterContainer returns the volume name on
	// its post-creation error paths, so cleanup still removes it.
	if volumeID != "" {
		trackVolume(volumeID)
	}
	if err != nil {
		log.WithError(err).Error("Failed to create router container")
		return err
	}

	name := fmt.Sprintf("router-goi2p-%d", routerID)
	addCreated(Router{
		ID:          routerID,
		Type:        "goi2p",
		Name:        name,
		ContainerID: containerID,
		VolumeName:  volumeID,
		IP:          nextIP,
		Floodfill:   floodfillMode,
	})

	if err := logMgr.StartCapture(ctx, containerID, name); err != nil {
		log.WithError(err).Error("Failed to start log capture")
		fmt.Printf("Warning: log capture for %s unavailable: %v\n", name, err)
	}
	return nil
}

func addI2PDRouter(cli *client.Client, ctx context.Context, floodfillMode bool) error {
	mu.Lock()
	defer mu.Unlock()
	routerID := nextRouterID()

	log.WithField("routerID", routerID).Debug("Adding new i2pd router")

	// Calculate next IP
	incr := routerID + 1
	if incr > 255 {
		log.Error("Maximum number of nodes reached (254)")
		return fmt.Errorf("too many nodes! (254)")
	}
	nextIP := fmt.Sprintf("172.28.0.%d", incr)

	log.WithFields(map[string]interface{}{
		"routerID": routerID,
		"ip":       nextIP,
	}).Debug("Generating router configuration")

	// Generate the configuration data
	configData, err := i2pd.GenerateRouterConfig(routerID, nextIP, i2pControlPassword, floodfillMode)
	if err != nil {
		log.WithError(err).Error("Failed to generate i2pd router config")
		return err
	}

	// Create configuration volume
	volumeName := docker_control.ConfigVolumeName("i2pd", routerID)
	createOptions := volume.CreateOptions{
		Name: volumeName,
	}
	_, err = cli.VolumeCreate(ctx, createOptions)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"volumeName": volumeName,
			"error":      err,
		}).Error("Failed to create volume")
		return err
	}
	// Track the volume now, before the copy/container steps that can fail, so
	// a partially-added router's volume is still cleaned up.
	trackVolume(volumeName)

	// Copy configuration to volume
	err = i2pd.CopyConfigToVolume(cli, ctx, volumeName, configData)
	if err != nil {
		log.WithFields(map[string]interface{}{
			"volumeName": volumeName,
			"error":      err,
		}).Error("Failed to copy config to volume")
		return err
	}

	// Create and start router container
	containerID, err := i2pd.CreateRouterContainer(cli, ctx, routerID, nextIP, NETWORK, volumeName)
	if err != nil {
		log.WithError(err).Error("Failed to create i2pd router container")
		return err
	}

	name := fmt.Sprintf("router-i2pd-%d", routerID)
	addCreated(Router{
		ID:          routerID,
		Type:        "i2pd",
		Name:        name,
		ContainerID: containerID,
		VolumeName:  volumeName,
		IP:          nextIP,
		Floodfill:   floodfillMode,
	})

	if err := logMgr.StartCapture(ctx, containerID, name); err != nil {
		log.WithError(err).Error("Failed to start log capture")
		fmt.Printf("Warning: log capture for %s unavailable: %v\n", name, err)
	}
	return nil
}

// addI2PJavaRouter adds a Java I2P router node. Java netDb sync is not wired
// into the shared-volume sync commands yet, so a Java node bootstraps from its
// own reseed/seed files; it is included for floodfill-configuration coverage
// across every supported implementation.
func addI2PJavaRouter(cli *client.Client, ctx context.Context, floodfillMode bool) error {
	mu.Lock()
	defer mu.Unlock()
	routerID := nextRouterID()

	log.WithField("routerID", routerID).Debug("Adding new Java I2P router")

	incr := routerID + 1
	if incr > 255 {
		log.Error("Maximum number of nodes reached (254)")
		return fmt.Errorf("too many nodes! (254)")
	}
	nextIP := fmt.Sprintf("172.28.0.%d", incr)

	configData := i2pjava.GenerateRouterConfig(routerID, nextIP, i2pControlPassword, floodfillMode)

	volumeName, err := i2pjava.CreateConfigVolume(cli, ctx, routerID)
	if err != nil {
		log.WithError(err).Error("Failed to create Java config volume")
		return err
	}
	// Track the volume now, before the copy/container steps that can fail.
	trackVolume(volumeName)

	if err := i2pjava.CopyConfigToVolume(cli, ctx, volumeName, configData); err != nil {
		log.WithError(err).Error("Failed to copy Java config to volume")
		return err
	}

	containerID, err := i2pjava.CreateRouterContainer(cli, ctx, routerID, nextIP, NETWORK, volumeName)
	if err != nil {
		log.WithError(err).Error("Failed to create Java router container")
		return err
	}

	name := fmt.Sprintf("router-i2pjava-%d", routerID)
	addCreated(Router{
		ID:          routerID,
		Type:        "i2pjava",
		Name:        name,
		ContainerID: containerID,
		VolumeName:  volumeName,
		IP:          nextIP,
		Floodfill:   floodfillMode,
	})

	if err := logMgr.StartCapture(ctx, containerID, name); err != nil {
		log.WithError(err).Error("Failed to start log capture")
		fmt.Printf("Warning: log capture for %s unavailable: %v\n", name, err)
	}
	return nil
}

// syncShared publishes every router's netDb knowledge to the shared volume.
func syncShared(cli *client.Client, ctx context.Context) {
	log.Debug("Syncing netDb from all routers to the shared volume")
	for _, r := range routers {
		var err error
		switch r.Type {
		case "i2pd":
			err = i2pd.SyncNetDbToShared(cli, ctx, r.ContainerID, sharedVolumeName)
		case "goi2p":
			err = goi2pnode.SyncNetDbToShared(cli, ctx, r.ContainerID)
		case "i2pjava":
			err = i2pjava.SyncNetDbToShared(cli, ctx, r.ContainerID)
		}
		if err != nil {
			fmt.Printf("Failed to sync netDb from %s to shared volume: %v\n", r.Name, err)
		} else {
			fmt.Printf("Successfully synced netDb from %s to shared volume\n", r.Name)
		}
	}
}

// syncNetDb distributes the shared netDb to every router, then syncs each
// i2pd router's RouterInfo back into the shared netDb and re-distributes it
// inside the container (two-pass, matching the original sync semantics).
func syncNetDb(cli *client.Client, ctx context.Context) {
	log.Debug("Syncing netDb from shared volume to all routers")
	for _, r := range routers {
		var err error
		switch r.Type {
		case "i2pd":
			err = i2pd.SyncSharedToNetDb(cli, ctx, r.ContainerID, sharedVolumeName)
		case "goi2p":
			err = goi2pnode.SyncSharedToNetDb(cli, ctx, r.ContainerID)
		case "i2pjava":
			err = i2pjava.SyncSharedToNetDb(cli, ctx, r.ContainerID)
		}
		if err != nil {
			fmt.Printf("Failed to sync netDb to %s: %v\n", r.Name, err)
		} else {
			fmt.Printf("Successfully synced netDb to %s from shared volume\n", r.Name)
		}
	}

	log.Debug("Syncing RouterInfo from each i2pd router to the shared netDb")
	for _, r := range routers {
		if r.Type != "i2pd" {
			continue
		}
		err := i2pd.SyncRouterInfoToNetDb(cli, ctx, r.ContainerID, sharedVolumeName)
		if err != nil {
			fmt.Printf("Failed to sync RouterInfo from %s to shared netDb: %v\n", r.Name, err)
		} else {
			fmt.Printf("Successfully synced RouterInfo from %s to shared netDb\n", r.Name)
		}
	}

	// i2pd and Java only read their netDb from disk at startup, so restart
	// those routers to make them load the freshly synced RouterInfos. (go-i2p
	// re-reads its netDb on demand and needs no restart.)
	for _, r := range routers {
		if r.Type != "i2pd" && r.Type != "i2pjava" {
			continue
		}
		timeout := 10 // seconds
		err := cli.ContainerRestart(ctx, r.ContainerID, container.StopOptions{Timeout: &timeout})
		if err != nil {
			// A stop can race PID-1 death into a zombie the daemon cannot
			// kill; retry once after a short pause before giving up.
			fmt.Printf("Failed to restart %s to load synced netDb: %v; retrying\n", r.Name, err)
			time.Sleep(2 * time.Second)
			err = cli.ContainerRestart(ctx, r.ContainerID, container.StopOptions{Timeout: &timeout})
		}
		if err != nil {
			fmt.Printf("Failed to restart %s to load synced netDb: %v\n", r.Name, err)
		} else {
			fmt.Printf("Restarted %s to load synced netDb\n", r.Name)
		}
	}
}

// i2pd transports page session lines look like (after HTML tag stripping):
//
//	qGsu: 172.28.0.3:4567 &#8658;  [411894:465166]
//
// ident, peer endpoint, then [sent:received] bytes.
var i2pdSessionRe = regexp.MustCompile(`([A-Za-z0-9~-]{4}):\s+(\d+\.\d+\.\d+\.\d+):(\d+)\s+\S*\s*\[(\d+):(\d+)\]`)

// showPeers reports transport-level connectivity: i2pd's own NTCP2/SSU2
// session table (covers UDP), established TCP sessions, and interface byte
// counters — the ground truth for "are the routers actually talking".
func showPeers(cli *client.Client, ctx context.Context) {
	if len(routers) == 0 {
		fmt.Println("No routers running")
		return
	}

	ipToName := make(map[string]string, len(routers))
	for _, r := range routers {
		ipToName[r.IP] = r.Name
	}

	for _, r := range routers {
		counters, err := docker_control.ExecInContainer(cli, ctx, r.ContainerID, []string{
			"sh", "-c",
			"echo $(cat /sys/class/net/eth0/statistics/rx_bytes) $(cat /sys/class/net/eth0/statistics/tx_bytes)",
		})
		rxTx := strings.Fields(strings.TrimSpace(counters))
		traffic := ""
		if err == nil && len(rxTx) == 2 {
			traffic = fmt.Sprintf("rx=%s bytes, tx=%s bytes", rxTx[0], rxTx[1])
		}
		fmt.Printf("\n%s (%s) %s\n", r.Name, r.IP, traffic)

		found := false

		// i2pd reports its transport sessions (including UDP-based SSU2)
		// on the webconsole transports page.
		if r.Type == "i2pd" {
			out, err := docker_control.ExecInContainer(cli, ctx, r.ContainerID, []string{
				"sh", "-c",
				`wget -qO- "http://127.0.0.1:7070/?page=transports" 2>/dev/null | sed 's/<[^>]*>/ /g'`,
			})
			if err == nil {
				transport := "?"
				for _, line := range strings.Split(out, "\n") {
					if strings.Contains(line, "NTCP") {
						transport = "NTCP2"
					} else if strings.Contains(line, "SSU") {
						transport = "SSU2"
					}
					if match := i2pdSessionRe.FindStringSubmatch(line); match != nil {
						peer := ipToName[match[2]]
						if peer == "" {
							peer = match[2]
						}
						fmt.Printf("  %s session -> %s (%s:%s) sent=%s recv=%s bytes\n",
							transport, peer, match[2], match[3], match[4], match[5])
						found = true
					}
				}
			}
		}

		// TCP view (catches NTCP2 and anything go-i2p establishes)
		out, err := docker_control.ExecInContainer(cli, ctx, r.ContainerID, []string{
			"sh", "-c",
			"netstat -tn 2>/dev/null | grep ESTABLISHED | grep 172.28. || true",
		})
		if err != nil {
			fmt.Printf("  error inspecting connections: %v\n", err)
			continue
		}
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) < 5 {
				continue
			}
			remoteIP, _, _ := strings.Cut(fields[4], ":")
			peer := ipToName[remoteIP]
			if peer == "" {
				peer = remoteIP
			}
			fmt.Printf("  ESTABLISHED TCP %s -> %s (%s)\n", fields[3], peer, fields[4])
			found = true
		}
		if !found {
			fmt.Println("  no active transport sessions")
		}
	}
	fmt.Println("\nNote: SSU2 sessions (UDP) come from i2pd's webconsole; go-i2p sessions only appear in the TCP view.")
}

// verifyNetDb reports how many RouterInfos each router has in its netDb,
// plus the shared volume total.
func verifyNetDb(cli *client.Client, ctx context.Context) {
	if len(routers) == 0 {
		fmt.Println("No routers running")
		return
	}

	// Only i2pd routers publish a RouterInfo right now, so that's the ceiling
	expected := 0
	for _, r := range routers {
		if r.Type == "i2pd" {
			expected++
		}
	}

	fmt.Printf("\n%-20s %-8s %-15s %-10s\n", "NAME", "TYPE", "NETDB RI COUNT", "EXPECTED")
	fmt.Println(strings.Repeat("-", 60))
	for _, r := range routers {
		var netDbDir string
		switch r.Type {
		case "i2pd":
			netDbDir = i2pd.I2PDDataDir + "/netDb"
		case "goi2p":
			netDbDir = goi2pnode.GoI2PNetDbDir
		}
		countCmd := []string{
			"sh", "-c",
			fmt.Sprintf("find %s -name 'routerInfo-*.dat' 2>/dev/null | wc -l", netDbDir),
		}
		out, err := docker_control.ExecInContainer(cli, ctx, r.ContainerID, countCmd)
		if err != nil {
			fmt.Printf("%-20s %-8s error: %v\n", r.Name, r.Type, err)
			continue
		}
		fmt.Printf("%-20s %-8s %-15s %-10d\n", r.Name, r.Type, strings.TrimSpace(out), expected)
	}

	sharedCmd := []string{"sh", "-c", "find /shared/netDb -name 'routerInfo-*.dat' 2>/dev/null | wc -l"}
	out, err := docker_control.ExecInContainer(cli, ctx, routers[0].ContainerID, sharedCmd)
	if err != nil {
		fmt.Printf("Failed to count shared netDb RouterInfos: %v\n", err)
		return
	}
	fmt.Printf("\nShared volume RouterInfos: %s\n", strings.TrimSpace(out))
}

// streamLogs streams captured router logs to the terminal until the user
// presses Enter. target is a router name or "all".
func streamLogs(rl *readline.Instance, target string) {
	var (
		ch    <-chan string
		unsub func()
		err   error
	)
	if target == "all" {
		ch, unsub = logMgr.SubscribeAll()
	} else {
		ch, unsub, err = logMgr.Subscribe(target)
		if err != nil {
			fmt.Println(err)
			names := logMgr.Names()
			if len(names) > 0 {
				fmt.Printf("Available routers: %s\n", strings.Join(names, ", "))
			}
			return
		}
	}
	defer unsub()

	fmt.Println("--- streaming logs, press Enter to stop ---")
	done := make(chan struct{})
	go func() {
		for {
			select {
			case line := <-ch:
				fmt.Println(line)
			case <-done:
				return
			}
		}
	}()
	rl.Readline()
	close(done)
}

// dashboardFlags defines the dashboard-related command line flags shared by
// interactive and standalone modes.
func dashboardFlags(fs *flag.FlagSet) {
	fs.StringVar(&dashBindAddr, "dashboard-addr", "127.0.0.1:8765",
		"dashboard listen address (keep loopback unless you know better)")
	fs.BoolVar(&dashDisabled, "no-dashboard", false,
		"do not start the status dashboard with the testnet")
	fs.BoolVar(&dashInsecureTLS, "insecure-tls", false,
		"skip TLS verification for i2pd I2PControl (explicit opt-in; warns)")
	fs.DurationVar(&dashPollInterval, "poll-interval", 5*time.Second,
		"how often the dashboard polls every router's I2PControl interface")
	fs.IntVar(&dashHistorySamples, "history-samples", web.HistorySamples,
		"how many samples the dashboard keeps per router and for network charts")
	fs.StringVar(&dashSessionID, "session-id", "",
		"session file to record into / resume under logs/sessions (default: new session named by start time)")
	fs.IntVar(&dashTopologyInferredCap, "topology-inferred-cap", topology.DefaultMaxInferredPerRouter,
		"max netDb-inferred edges per router in the topology graph; raise for large rosters (0 = default)")
	fs.BoolVar(&dashForceLayout, "topology-force-layout", false,
		"use a force-directed topology layout instead of the connectivity ring")
}

func main() {
	ctx := context.Background()

	fs := flag.NewFlagSet("go-i2p-testnet", flag.ExitOnError)
	dashboardFlags(fs)
	standalone := fs.Bool("dashboard", false,
		"run only the dashboard against the currently running testnet (discovered from Docker)")
	script := fs.String("script", "",
		"run a scenario script (one CLI command per line) non-interactively, then exit")
	fs.Parse(os.Args[1:])

	// Validate dashboard tuning flags before anything starts.
	if dashPollInterval <= 0 {
		fmt.Fprintln(os.Stderr, "-poll-interval must be positive")
		os.Exit(2)
	}
	if dashHistorySamples <= 0 {
		fmt.Fprintln(os.Stderr, "-history-samples must be positive")
		os.Exit(2)
	}
	if dashSessionID != "" && !web.SafeSessionID(dashSessionID) {
		fmt.Fprintln(os.Stderr, "-session-id may only contain letters, digits, '-' and '_'")
		os.Exit(2)
	}

	// Initialize Docker client
	log.Debug("Initializing Docker client")
	cli, err := client.NewClientWithOpts(client.FromEnv, client.WithAPIVersionNegotiation())
	if err != nil {
		log.WithError(err).Fatal("Failed to create Docker client")
	}

	// Resolve the I2PControl password before any router config is generated.
	// Env > logs/.i2pcontrol-password > freshly generated (file, 0600).
	// The well-known default is refused unless local testing is opted in.
	i2pControlPassword, err = dashboard.ResolvePassword("logs")
	if err != nil {
		log.WithError(err).Fatal("I2PControl password configuration failed")
	}

	// Routers are configured at "info" because i2pd echoes the I2PControl
	// password it authenticates with at "debug", and container stdout is
	// readable by anyone with `docker logs`. The captured files under ./logs
	// are scrubbed either way; this only warns that the raw log is not.
	if i2pd.RouterLogLevelIsVerbose() {
		fmt.Printf("WARNING: i2pd routers run at debug level (%s=debug); i2pd prints the I2PControl password to its own stdout. ./logs/ files are scrubbed, `docker logs` is not.\n", i2pd.EnvRouterLogLevel)
		log.Warn("router debug logging enabled: I2PControl password will appear in raw container logs")
	}

	// Standalone dashboard mode: poll the live testnet discovered from
	// Docker, serve the UI, wait for a signal. No CLI, no lifecycle changes.
	if *standalone {
		if dashDisabled {
			fmt.Println("nothing to do: -dashboard and -no-dashboard are mutually exclusive")
			os.Exit(2)
		}
		sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
		defer stop()
		if err := startDashboard(cli, sigCtx, true); err != nil {
			log.WithError(err).Fatal("dashboard failed to start")
		}
		fmt.Println("press Ctrl-C to stop")
		<-sigCtx.Done()
		stopDashboard()
		return
	}

	// Capture router logs to per-router files under ./logs. This is wired
	// before both the scenario and interactive paths: the scenario runner's
	// add/stop steps call logMgr (StartCapture/StopAll), so it must be
	// non-nil there too, and a scenario run should produce the same captured
	// logs as typing the commands by hand. Standalone dashboard mode returned
	// above and deliberately leaves logMgr nil (it has no containers to
	// capture; the dashboard reads logs written by a prior CLI run).
	logMgr = monitor.NewLogManager(cli, "logs")
	// Routers may echo this password in their own (captured) logs; scrub it.
	logMgr.SetSecrets(i2pControlPassword)

	// Scenario mode: run a scripted scenario non-interactively, then exit.
	// The same lifecycle functions the interactive loop uses are invoked, so
	// a scenario produces exactly the same containers, logs and session
	// recording as typing the commands by hand.
	if *script != "" {
		// F-03: keep err in scope so a failing scenario is reflected in the
		// process exit code (runScenario returns an error on the first
		// failing step; automation and CI gate on that).
		scenarioErr := runScenario(cli, ctx, *script)
		if scenarioErr != nil {
			log.WithError(scenarioErr).Error("scenario failed")
		}
		if running {
			stopScenarioTestnet(cli, ctx)
		}
		stopDashboard()
		if scenarioErr != nil {
			os.Exit(1)
		}
		return
	}

	// Ensure cleanup is performed on exit
	defer func() {
		if running {
			log.Debug("Performing cleanup on exit")
			logMgr.StopAll()
			cleanup(cli, ctx, createdContainers, createdVolumes, NETWORK)
		}
		stopDashboard()
	}()

	// Set up signal handling to gracefully handle termination
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)

	// Begin command loop
	// Setup readline for command line input
	log.Debug("Initializing readline interface")
	rl, err := readline.NewEx(&readline.Config{
		Prompt:          "\033[31mgo-i2p-testnet»\033[0m ",
		AutoComplete:    completer,
		HistoryFile:     "/tmp/readline.tmp", // Optional: Enable command history
		InterruptPrompt: "^C",
		EOFPrompt:       "exit",
	})
	if err != nil {
		log.WithError(err).Fatal("Failed to initialize readline")
	}
	defer rl.Close()
	// A SIGINT/SIGTERM closes the readline instance, which unblocks the
	// pending Readline call so the loop exits and the deferred cleanup runs.
	// Without this, signals delivered to sigs would never wake a blocked
	// Readline, and (with piped stdin) an EOF would fall through to a wait
	// that never receives a signal and hangs forever.
	go func() {
		<-sigs
		fmt.Println("\nReceived interrupt signal. Initiating cleanup...")
		rl.Close()
	}()
	log.Debug("Starting command loop")
	fmt.Println("Logging is available, check README.md for details. Set env DEBUG_TESTNET to debug, warn or error")
	for {
		line, err := rl.Readline()
		if err != nil { // EOF
			break
		}
		line = strings.TrimSpace(line)
		parts := strings.Fields(line)
		if len(parts) == 0 {
			continue
		}

		log.WithField("command", parts[0]).Debug("Processing command")

		// handle commands
		switch parts[0] {
		case "help":
			showHelp()
		case "start":
			if running {
				fmt.Println("Testnet is already running")
			} else if err := start(cli, ctx); err != nil {
				fmt.Printf("failed to start testnet: %v\n", err)
			} else {
				if !dashDisabled {
					if err := startDashboard(cli, ctx, false); err != nil {
						fmt.Printf("dashboard failed to start: %v\n", err)
					}
				}
			}
		case "dashboard":
			if !running {
				fmt.Println("Testnet isn't running")
			} else if dashPoller != nil {
				fmt.Printf("Dashboard already running at http://%s/\n", dashBindAddr)
			} else if err := startDashboard(cli, ctx, false); err != nil {
				fmt.Printf("dashboard failed to start: %v\n", err)
			}
		case "stop":
			if running {
				stopDashboard()
				logMgr.StopAll()
				cleanup(cli, ctx, createdContainers, createdVolumes, NETWORK)
				running = false
				// Reset tracking so a subsequent start doesn't re-clean stale IDs
				mu.Lock()
				routers = nil
				createdContainers = nil
				createdVolumes = nil
				sharedVolumeName = ""
				mu.Unlock()
			} else {
				fmt.Println("Testnet isn't running")
			}
		case "status":
			status(cli, ctx)
		case "usage":
			if !running {
				fmt.Println("Testnet isn't running")
			} else {
				usage(cli, ctx)
			}
		case "build":
			if running {
				fmt.Println("Testnet is running, not safe to build")
			} else {
				err := buildImages(cli, ctx, false)
				if err != nil {
					fmt.Printf("failed to build images: %v\n", err)
				}
			}
		case "rebuild":
			if running {
				fmt.Println("Testnet is running, not safe to rebuild")
			} else {
				err := rebuildImages(cli, ctx)
				if err != nil {
					fmt.Printf("failed to rebuild images: %v\n", err)
				}
			}
		case "remove_images":
			if running {
				fmt.Println("Testnet is running, not safe to remove images")
			} else {
				err := removeImages(cli, ctx)
				if err != nil {
					fmt.Printf("failed to remove images: %v\n", err)
				}
			}
		case "add":
			if len(parts) < 2 {
				fmt.Println("Specify the type of router to add. Usage: add [goi2p_router|i2pd_router|i2pjava_router] [floodfill-mode]")
				continue
			}
			// Floodfill mode: an explicit third token wins, otherwise the
			// global TESTNET_FLOODFILL default (off when unset). Resolved once
			// so a bad mode is rejected before any container is created.
			mode, modeErr := resolveFloodfillMode(parts)
			if modeErr != nil {
				fmt.Printf("%v\n", modeErr)
				continue
			}
			switch parts[1] {
			case "goi2p_router":
				if !running {
					fmt.Println("Testnet isn't running")
				} else {
					err := addGOI2PRouter(cli, ctx, mode)
					if err != nil {
						fmt.Printf("failed to add router: %v\n", err)
					}
				}
			case "i2pd_router":
				if !running {
					fmt.Println("Testnet isn't running")
				} else {
					err := addI2PDRouter(cli, ctx, mode)
					if err != nil {
						fmt.Printf("failed to add router: %v\n", err)
					}
				}
			case "i2pjava_router":
				if !running {
					fmt.Println("Testnet isn't running")
				} else {
					err := addI2PJavaRouter(cli, ctx, mode)
					if err != nil {
						fmt.Printf("failed to add router: %v\n", err)
					}
				}
			default:
				fmt.Println("Unknown router type. Available types: goi2p_router, i2pd_router, i2pjava_router")
			}
		case "sync_shared":
			if !running {
				fmt.Println("Testnet isn't running")
			} else {
				syncShared(cli, ctx)
			}
		case "sync_netdb":
			if !running {
				fmt.Println("Testnet isn't running")
			} else {
				syncNetDb(cli, ctx)
			}
		case "sync":
			if !running {
				fmt.Println("Testnet isn't running")
			} else {
				syncShared(cli, ctx)
				syncNetDb(cli, ctx)
			}
		case "verify_netdb":
			if !running {
				fmt.Println("Testnet isn't running")
			} else {
				verifyNetDb(cli, ctx)
			}
		case "peers":
			if !running {
				fmt.Println("Testnet isn't running")
			} else {
				showPeers(cli, ctx)
			}
		case "logs":
			if len(parts) < 2 {
				fmt.Println("Usage: logs [all|<router-name>] (router names autocomplete)")
				continue
			}
			streamLogs(rl, parts[1])
		case "run":
			// Phase 3: run a scenario script non-interactively.
			if len(parts) < 2 {
				fmt.Println("Usage: run <scenario-file>")
				continue
			}
			if running {
				fmt.Println("Testnet is already running; stop it before running a scenario")
				continue
			}
			if err := runScenario(cli, ctx, parts[1]); err != nil {
				fmt.Printf("scenario failed: %v\n", err)
			}
			if running {
				stopScenarioTestnet(cli, ctx)
			}
			stopDashboard()
		case "exit":
			fmt.Println("Exiting...")
			stopDashboard()
			if running {
				logMgr.StopAll()
				cleanup(cli, ctx, createdContainers, createdVolumes, NETWORK)
				// Clear running so the deferred cleanup on return does not
				// repeat StopAll/cleanup (which would log spurious "failed to
				// remove" errors for already-removed resources).
				running = false
			}
			return

		case "hidden": // This is used for debugging and experimental reasons, not meant to be used for the end user
			if len(parts) < 2 {
				fmt.Println("Specify hidden command")
				continue
			}
			switch parts[1] {
			case "extract":
				if len(parts) < 4 {
					fmt.Println("Usage: hidden extract <containerID> <filePath>")
					continue
				}

				containerID := parts[2]
				filePath := parts[3]

				content, err := docker_control.ReadFileFromContainer(cli, ctx, containerID, filePath)
				if err != nil {
					fmt.Printf("Error extracting file: %v\n", err)
					continue
				}

				fmt.Println("File content:")
				fmt.Println(content)
			case "read_router_info":
				if len(parts) < 4 {
					fmt.Println("Usage: hidden read_router_info <containerID> <filePath>")
					continue
				}

				containerID := parts[2]
				filePath := parts[3]

				content, err := docker_control.ReadFileFromContainer(cli, ctx, containerID, filePath)
				if err != nil {
					fmt.Printf("Error extracting file: %v\n", err)
					continue
				}

				ri, _, err := router_info.ReadRouterInfo([]byte(content))
				if err != nil {
					fmt.Printf("Error reading router info: %v\n", err)
					continue
				}
				fmt.Println("Successfully read router info")
				fmt.Printf("Options: %v\n", ri.Options())
				fmt.Printf("Signature: %s\n", ri.Signature())
				good, err := ri.GoodVersion()
				if err != nil {
					fmt.Printf("Error checking good version: %v\n", err)
				} else {
					fmt.Printf("GoodVersion: %v\n", good)
				}
				identHash, err := ri.IdentHash()
				if err != nil {
					fmt.Printf("Error reading ident hash: %v\n", err)
				} else {
					encodedHash := base64.EncodeToString(identHash[:])
					fmt.Printf("IdentHash: %v\n", encodedHash)
				}
				fmt.Printf("Network: %v\n", ri.Network())
				fmt.Printf("Peersize: %v\n", ri.PeerSize())
				fmt.Printf("Published: %v\n", ri.Published())
				fmt.Printf("Reachable: %v\n", ri.Reachable())
				fmt.Printf("RouterAddressCount: %v\n", ri.RouterAddressCount())
				fmt.Printf("RouterAddresses: %v\n", ri.RouterAddresses())
				fmt.Printf("RouterIdentity: %v\n", ri.RouterIdentity())
				fmt.Printf("RouterVersion: %v\n", ri.RouterVersion())
				fmt.Printf("UnCongested: %v\n", ri.UnCongested())
			}

		default:
			fmt.Println("Unknown command. Type 'help' for a list of commands")
		}
	}

	// The loop exits on EOF (piped stdin) or after a signal closed readline
	// (see the signal goroutine above). Deferred cleanup runs on return.
}

func showHelp() {
	fmt.Println("Available commands:")
	fmt.Println("  help						- Show this help message")
	fmt.Println("  start						- Start the testnet")
	fmt.Println("  stop						- Stop testnet and cleanup routers")
	fmt.Println("  dashboard					- Show dashboard URL / start it if stopped")
	fmt.Println("  status					- Show status")
	fmt.Println("  usage                  			    - Show memory and CPU usage of router containers")
	fmt.Println("  build						- Build docker images for nodes")
	fmt.Println("  rebuild					- Rebuild docker images for nodes")
	fmt.Println("  remove_images					- Removes all node images")
	fmt.Println("  add <nodetype> [floodfill] 	- Node types: goi2p_router, i2pd_router, i2pjava_router")
	fmt.Println("                          	  - Optional floodfill mode: on|off (default from TESTNET_FLOODFILL, else off)")
	fmt.Println("  sync						- Full netDb sync: publish to shared volume, then distribute")
	fmt.Println("  sync_shared					- Publish each router's netDb to the shared volume")
	fmt.Println("  sync_netdb					- Distribute the shared netDb to every router")
	fmt.Println("  verify_netdb					- Show RouterInfo counts per router and in the shared volume")
	fmt.Println("  peers						- Show established transport sessions and traffic counters per router")
	fmt.Println("  logs [all|<router-name>]			- Stream router logs side-by-side (also written to ./logs/*.log)")
	fmt.Println("  run <scenario-file>				- Run a scripted scenario non-interactively (see scenarios/)")
	fmt.Println("  exit						- Exit the CLI")
}

func buildImages(cli *client.Client, ctx context.Context, noCache bool) error {
	log.WithField("noCache", noCache).Debug("Building go-i2p node image")
	err := goi2pnode.BuildImage(cli, ctx, noCache)
	if err != nil {
		log.WithError(err).Error("Failed to build go-i2p node image")
		return err
	}
	log.Debug("Successfully built go-i2p node image")

	log.WithField("noCache", noCache).Debug("Building i2pd node image")
	err = i2pd.BuildImage(cli, ctx, noCache)
	if err != nil {
		log.WithError(err).Error("Failed to build i2pd node image")
		return err
	}
	log.Debug("Successfully built i2pd node image")

	log.WithField("noCache", noCache).Debug("Building Java I2P node image")
	err = i2pjava.BuildImage(cli, ctx, noCache)
	if err != nil {
		log.WithError(err).Error("Failed to build Java I2P node image")
		return err
	}
	log.Debug("Successfully built Java I2P node image")

	return nil
}

func removeImages(cli *client.Client, ctx context.Context) error {
	log.Debug("Removing go-i2p node image")
	err := goi2pnode.RemoveImage(cli, ctx)
	if err != nil {
		log.WithError(err).Error("Failed to remove go-i2p node image")
		return err
	}
	log.Debug("Successfully removed go-i2p node image")

	log.Debug("Removing i2pd node image")
	err = i2pd.RemoveImage(cli, ctx)
	if err != nil {
		log.WithError(err).Error("Failed to remove i2pd node image")
		return err
	}
	log.Debug("Successfully removed i2pd node image")

	log.Debug("Removing Java I2P node image")
	err = i2pjava.RemoveImage(cli, ctx)
	if err != nil {
		log.WithError(err).Error("Failed to remove Java I2P node image")
		return err
	}
	log.Debug("Successfully removed Java I2P node image")

	return nil
}

func rebuildImages(cli *client.Client, ctx context.Context) error {
	log.Debug("Starting image rebuild process")
	err := removeImages(cli, ctx)
	if err != nil {
		log.WithError(err).Error("Failed during image removal step of rebuild")
		return err
	}
	// noCache: the go-i2p Dockerfile clones master with an unpinned `git clone`,
	// so a cached build would reuse a stale clone layer and keep an old binary.
	// A rebuild must bypass the layer cache to actually pick up upstream changes.
	err = buildImages(cli, ctx, true)
	if err != nil {
		log.WithError(err).Error("Failed during image build step of rebuild")
		return err
	}

	log.Debug("Successfully completed image rebuild")
	return nil
}
