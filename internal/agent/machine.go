package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"strings"
)

// machineIDFiles hold the machine's ID (systemd's, or D-Bus's where that's older); a variable for tests. In a container
// deploy/compose.agent.yaml mounts the Host's at the first.
var machineIDFiles = []string{"/etc/machine-id", "/var/lib/dbus/machine-id"}

// Machine is the machine the Agent runs on, as the sha256 (hex) of its ID, for the Control Plane's one Agent per
// machine (Q383); "" where it has none (macOS), said at Info: then nothing is checked. The ID itself is never sent.
// file, when set (OMEGACD_AGENT_MACHINE_ID_FILE), is read instead: tests run several Hosts' Agents on one machine.
func Machine(log *slog.Logger, file string) string {
	files := machineIDFiles
	if file != "" {
		files = []string{file}
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if id := strings.TrimSpace(string(b)); err == nil && id != "" {
			sum := sha256.Sum256([]byte(id))
			m := hex.EncodeToString(sum[:])
			log.Debug("machine", "file", f, "sha256", m)
			return m
		}
	}
	log.Info("no machine ID: the Control Plane can't check that this machine runs one Agent only (Q383)", "files", files)
	return ""
}
