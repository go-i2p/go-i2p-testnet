package i2pd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"

	"gopkg.in/ini.v1"

	"go-i2p-testnet/lib/utils"

	"github.com/docker/docker/api/types/container"
	"github.com/docker/docker/client"
)

// I2PDDataDir is the i2pd data directory inside router containers.
// The per-router config volume is mounted here and the container runs
// i2pd with --datadir pointing at it, so netDb, router.info and keys
// all live on the volume.
const I2PDDataDir = "/var/lib/i2pd"

// I2PDConfig represents the i2pd configuration.
// Only options valid on i2pd >= 2.44 are included; i2pd exits fatally
// on unrecognized config keys.
type I2PDConfig struct {
	// Global options (before any section)
	TunnelsConf   string `ini:"tunconf"`
	TunnelsDir    string `ini:"tunnelsdir"`
	CertsDir      string `ini:"certsdir"`
	Pidfile       string `ini:"pidfile"`
	Log           string `ini:"log"`
	Logfile       string `ini:"logfile,omitempty"`
	Loglevel      string `ini:"loglevel"`
	Logclftime    bool   `ini:"logclftime"`
	Daemon        bool   `ini:"daemon"`
	Family        string `ini:"family,omitempty"`
	Ifname        string `ini:"ifname,omitempty"`
	Ifname4       string `ini:"ifname4,omitempty"`
	Ifname6       string `ini:"ifname6,omitempty"`
	Address4      string `ini:"address4,omitempty"`
	Address6      string `ini:"address6,omitempty"`
	Host          string `ini:"host,omitempty"`
	Port          int    `ini:"port"`
	IPv4          bool   `ini:"ipv4"`
	IPv6          bool   `ini:"ipv6"`
	Bandwidth     string `ini:"bandwidth"`
	Share         int    `ini:"share"`
	Notransit     bool   `ini:"notransit"`
	Floodfill     bool   `ini:"floodfill"`
	Service       bool   `ini:"service"`
	Datadir       string `ini:"datadir"`
	Netid         int    `ini:"netid"`
	Nat           bool   `ini:"nat"`
	ReservedRange bool   `ini:"reservedrange"`
	// Sections
	NTCP2      NTCP2Config      `ini:"ntcp2"`
	SSU2       SSU2Config       `ini:"ssu2"`
	HTTP       HTTPConfig       `ini:"http"`
	I2PControl I2PControlConfig `ini:"i2pcontrol"`
	Reseed     ReseedConfig     `ini:"reseed"`
	Limits     LimitsConfig     `ini:"limits"`
	Persist    PersistConfig    `ini:"persist"`
	Nettime    NettimeConfig    `ini:"nettime"`
}

// NTCP2 Section
type NTCP2Config struct {
	Enabled   bool `ini:"enabled"`
	Published bool `ini:"published"`
	Port      int  `ini:"port"`
}

// SSU2 Section
type SSU2Config struct {
	Enabled   bool `ini:"enabled"`
	Published bool `ini:"published"`
	Port      int  `ini:"port"`
}

// HTTP Section
type HTTPConfig struct {
	Enabled bool   `ini:"enabled"`
	Address string `ini:"address"`
	Port    int    `ini:"port"`
	Webroot string `ini:"webroot"`
	Auth    bool   `ini:"auth"`
	User    string `ini:"user,omitempty"`
	Pass    string `ini:"pass,omitempty"`
	Lang    string `ini:"lang"`
}

// I2PControl Section
// Exposes the I2PControl JSON-RPC interface (HTTPS on i2pd) that the
// testnet dashboard polls. Password comes from the testnet's shared
// dashboard password; it is never logged.
type I2PControlConfig struct {
	Enabled  bool   `ini:"enabled"`
	Address  string `ini:"address"`
	Port     int    `ini:"port"`
	Password string `ini:"password,omitempty"`
	Cert     string `ini:"cert,omitempty"`
	Key      string `ini:"key,omitempty"`
}

// Reseed Section
type ReseedConfig struct {
	Verify    bool   `ini:"verify"`
	URLs      string `ini:"urls"`
	YggURLs   string `ini:"yggurls,omitempty"`
	File      string `ini:"file,omitempty"`
	ZipFile   string `ini:"zipfile,omitempty"`
	Proxy     string `ini:"proxy,omitempty"`
	Threshold int    `ini:"threshold"`
}

// Limits Section
type LimitsConfig struct {
	TransitTunnels int     `ini:"transittunnels"`
	OpenFiles      int     `ini:"openfiles"`
	CoreSize       int     `ini:"coresize"`
	Zombies        float64 `ini:"zombies"`
}

// Persist Section
type PersistConfig struct {
	Profiles    bool `ini:"profiles"`
	Addressbook bool `ini:"addressbook"`
}

// Nettime Section
type NettimeConfig struct {
	Enabled         bool   `ini:"enabled"`
	NtpServers      string `ini:"ntpservers"`
	NtpSyncInterval int    `ini:"ntpsyncinterval"`
}

// EnvRouterLogLevel opts a router back in to verbose logging.
const EnvRouterLogLevel = "TESTNET_I2PD_LOGLEVEL"

// defaultRouterLogLevel is what routers run at. "info" is deliberate: i2pd
// prints the I2PControl password it was authenticated with at "debug", and
// container stdout is visible to anyone who can run `docker logs`.
const defaultRouterLogLevel = "info"

// RouterLogLevel returns the log level to configure routers at, honouring the
// operator override. Anything unrecognised falls back to the safe default,
// because i2pd exits fatally on an invalid loglevel and a typo should not stop
// the testnet.
func RouterLogLevel() string {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(EnvRouterLogLevel)))
	switch v {
	case "debug", "info", "warn", "error":
		return v
	default:
		return defaultRouterLogLevel
	}
}

// RouterLogLevelIsVerbose reports whether routers are running at debug level,
// so the caller can warn the operator that credentials will appear in raw
// container logs.
func RouterLogLevelIsVerbose() bool {
	return RouterLogLevel() == "debug"
}

func GenerateDefaultI2PDConfig() *I2PDConfig {
	return &I2PDConfig{
		// Global options (before any section)
		TunnelsConf: I2PDDataDir + "/tunnels.conf",
		TunnelsDir:  I2PDDataDir + "/tunnels.d/",
		CertsDir:    "/usr/share/i2pd/certificates",
		Pidfile:     "/run/i2pd.pid",
		Log:         "stdout",
		Logfile:     "",
		// info, not debug: at debug level i2pd echoes the I2PControl
		// password it was handed on Authenticate ("I2PControl: Authenticate
		// API=1 <password>"), and that reaches `docker logs` in cleartext.
		// The dashboard's captured files scrub it, but the raw container log
		// is outside our control. Set TESTNET_I2PD_LOGLEVEL=debug to opt back
		// in when debugging a router; the testnet warns when you do.
		Loglevel:   RouterLogLevel(),
		Logclftime: false,
		Daemon:     false,
		Family:     "",
		Host:       "",
		Port:       4567,
		IPv4:       true,
		IPv6:       false,
		Bandwidth:  "L",
		Share:      100,
		Notransit:  false,
		Floodfill:  true,
		Service:    false,
		Datadir:    I2PDDataDir,
		Netid:      2,
		Nat:        true,

		// NTCP2 section
		NTCP2: NTCP2Config{
			Enabled:   true,
			Published: true,
			Port:      4567,
		},

		// SSU2 section
		SSU2: SSU2Config{
			Enabled:   true,
			Published: true,
			Port:      4567,
		},

		// HTTP section (webconsole)
		HTTP: HTTPConfig{
			Enabled: true,
			Address: "127.0.0.1",
			Port:    7070,
			Webroot: "/",
			Auth:    false,
			Lang:    "english",
		},

		// I2PControl section: disabled by default (matches i2pd's own
		// default); GenerateRouterConfig enables it for testnet routers so
		// the dashboard can poll them.
		I2PControl: I2PControlConfig{
			Enabled: false,
			Address: "127.0.0.1",
			Port:    7650,
		},

		// Reseed section
		Reseed: ReseedConfig{
			Verify:    true,
			URLs:      "https://reseed.i2p-projekt.de/,https://i2p.mooo.com/netDb/,https://netdb.i2p2.no/",
			Threshold: 25,
		},

		// Limits section
		Limits: LimitsConfig{
			TransitTunnels: 10000,
			OpenFiles:      0,
			CoreSize:       0,
			Zombies:        0.00,
		},

		// Persist section
		Persist: PersistConfig{
			Profiles:    true,
			Addressbook: true,
		},

		// Nettime section
		Nettime: NettimeConfig{
			Enabled:         false,
			NtpServers:      "pool.ntp.org",
			NtpSyncInterval: 72,
		},
	}
}

// GenerateRouterConfig builds the i2pd.conf for one testnet router.
// i2pControlPassword enables the I2PControl endpoint the dashboard polls;
// it is written to the router config only and must never be logged.
// floodfill toggles i2pd's floodfill role (it advertises the "f" capability
// and serves DatabaseStore lookups); the testnet defaults routers to
// non-floodfill, see lib/floodfill.
func GenerateRouterConfig(routerID int, ip, i2pControlPassword string, floodfill bool) (string, error) {
	log.WithFields(map[string]interface{}{
		"routerID":  routerID,
		"ip":        ip,
		"floodfill": floodfill,
	}).Debug("Starting i2pd router config generation")

	// Initialize default configuration and adjust it for the isolated testnet
	config := GenerateDefaultI2PDConfig()
	config.Netid = 5
	config.ReservedRange = false
	config.Nat = false
	config.Floodfill = floodfill
	// Publish the container IP so peers can reach this router
	config.Host = ip
	// Serve I2PControl on the container's routable testnet IP so the
	// dashboard (running on the Docker host) can reach it over the
	// internal bridge. i2pd generates a self-signed TLS cert for it into
	// the datadir on first start, which the dashboard pins.
	config.I2PControl = I2PControlConfig{
		Enabled:  true,
		Address:  ip,
		Port:     7650,
		Password: i2pControlPassword,
	}
	// The testnet network is internal-only: never attempt clearnet reseed
	config.Reseed = ReseedConfig{
		Verify:    false,
		URLs:      "",
		Threshold: 0,
	}
	config.Persist.Profiles = false

	// Create an INI file from the struct
	iniFile := ini.Empty()
	err := iniFile.ReflectFrom(config)
	if err != nil {
		log.WithError(err).Error("Failed to reflect config struct to INI file")
		return "", err
	}

	// Write INI file to a string
	var buffer bytes.Buffer
	_, err = iniFile.WriteTo(&buffer)
	if err != nil {
		log.WithError(err).Error("Failed to write INI file to buffer")
		return "", err
	}

	configData := buffer.String()

	// The config contains the I2PControl password; never log it verbatim.
	log.WithFields(map[string]interface{}{
		"routerID": routerID,
		"config":   RedactConfigPassword(configData),
	}).Debug("i2pd router configuration generated successfully")

	return configData, nil
}

// RedactConfigPassword masks password values in config text so generated
// configs can be logged for debugging without leaking the I2PControl
// password. Exported so the behaviour is testable against the real generator
// rather than a re-implementation in a test file.
func RedactConfigPassword(configData string) string {
	lines := strings.Split(configData, "\n")
	for i, line := range lines {
		if strings.Contains(strings.ToLower(strings.TrimSpace(line)), "password") {
			if eq := strings.Index(line, "="); eq >= 0 {
				lines[i] = line[:eq+1] + " [redacted]"
			}
		}
	}
	return strings.Join(lines, "\n")
}

func CopyConfigToVolume(cli *client.Client, ctx context.Context, volumeName, configData string) error {
	// Create a temporary container to copy data into the volume
	log.WithField("volumeName", volumeName).Debug("Starting config copy to volume")

	tempContainerConfig := &container.Config{
		Image:      "alpine",
		Tty:        false,
		WorkingDir: I2PDDataDir,
		Cmd:        []string{"sh", "-c", "mkdir -p " + I2PDDataDir + " && sleep 1d"},
	}

	hostConfig := &container.HostConfig{
		Binds: []string{
			fmt.Sprintf("%s:%s", volumeName, I2PDDataDir),
		},
	}

	log.WithFields(map[string]interface{}{
		"image":      tempContainerConfig.Image,
		"volumeName": volumeName,
	}).Debug("Creating temporary container")

	resp, err := cli.ContainerCreate(ctx, tempContainerConfig, hostConfig, nil, nil, "")
	if err != nil {
		log.WithError(err).Error("Failed to create temporary container")
		return fmt.Errorf("error creating temporary container: %v", err)
	}
	defer func() {
		log.WithField("containerID", resp.ID).Debug("Removing temporary container")
		removeOptions := container.RemoveOptions{Force: true}
		err := cli.ContainerRemove(ctx, resp.ID, removeOptions)
		if err != nil {
			log.WithError(err).Error("Failed to remove temporary container")
		}
	}()

	// Start the container
	log.WithField("containerID", resp.ID).Debug("Starting temporary container")
	startOptions := container.StartOptions{}
	if err := cli.ContainerStart(ctx, resp.ID, startOptions); err != nil {
		log.WithError(err).Error("Failed to start temporary container")
		return fmt.Errorf("error starting temporary container: %v", err)
	}

	// Copy the configuration file into the container
	log.Debug("Creating tar archive of config data")
	tarReader, err := utils.CreateTarArchive("i2pd.conf", configData)
	if err != nil {
		log.WithError(err).Error("Failed to create tar archive")
		return fmt.Errorf("error creating tar archive: %v", err)
	}

	// Copy to the container's volume-mounted directory
	log.WithField("containerID", resp.ID).Debug("Copying config to container")
	err = cli.CopyToContainer(ctx, resp.ID, I2PDDataDir, tarReader, container.CopyToContainerOptions{})
	if err != nil {
		log.WithError(err).Error("Failed to copy config to container")
		return fmt.Errorf("error copying to container: %v", err)
	}

	// Stop the container
	log.WithField("containerID", resp.ID).Debug("Stopping temporary container")
	stopOptions := container.StopOptions{}
	if err := cli.ContainerStop(ctx, resp.ID, stopOptions); err != nil {
		log.WithError(err).Error("Failed to stop temporary container")
		return fmt.Errorf("error stopping temporary container: %v", err)
	}

	log.Debug("Successfully copied config to volume")
	return nil
}
