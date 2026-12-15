# Java I2P router node.
#
# The previous base (eclipse-temurin + `apk add i2p`) never worked: Alpine has
# no Java `i2p` package (only `i2pd`), so this image could not build. The
# official geti2p/i2p image ships a current Java router plus an entrypoint that
# bootstraps and launches it, and rewrites router.config keys (ports, bind
# host) from EXT_PORT / IP_ADDR while preserving the floodfill keys the testnet
# writes into the mounted config volume.
#
# Config lives at /i2p/.i2p (I2P_DIR_CONFIG); the testnet mounts its per-router
# volume there.
FROM geti2p/i2p:latest

# Web console, I2CP, SAM, and the I2NP transport port.
EXPOSE 7657 7654 7656 12345
