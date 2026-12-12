package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/obleey/omegacd/internal/logging"
)

// Q383: the machine is the sha256 of its ID, from the first file that has one, so the ID itself is never sent; none is
// said at Info; the ID never shows above Debug.
func TestMachine(t *testing.T) {
	dir := t.TempDir()
	old := machineIDFiles
	t.Cleanup(func() { machineIDFiles = old })
	const id = "0123456789abcdef0123456789abcdef"
	empty, dbus := filepath.Join(dir, "machine-id"), filepath.Join(dir, "dbus-machine-id")
	os.WriteFile(empty, []byte("\n"), 0o644) // systemd's before it has one
	os.WriteFile(dbus, []byte(id+"\n"), 0o644)
	machineIDFiles = []string{filepath.Join(dir, "missing"), empty, dbus}
	logs := &logging.Buffer{}
	log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	sum := sha256.Sum256([]byte(id))
	if m := Machine(log, ""); m != hex.EncodeToString(sum[:]) {
		t.Fatalf("machine %q", m)
	}
	if strings.Contains(logs.String(), id) {
		t.Fatalf("the ID logged above debug:\n%s", logs)
	}
	if m := Machine(log, empty); m != "" { // OMEGACD_AGENT_MACHINE_ID_FILE: that file alone
		t.Fatalf("the file given: %q", m)
	}
	machineIDFiles = []string{filepath.Join(dir, "missing")}
	if m := Machine(log, ""); m != "" || !strings.Contains(logs.String(), "no machine ID: the Control Plane can't check") {
		t.Fatalf("none: %q\n%s", m, logs)
	}
}
