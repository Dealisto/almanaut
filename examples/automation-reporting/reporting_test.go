//go:build linux

package reporting_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPayloadAndSenderAreIndependent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("ALMANAUT_REPORT_DIR", dir)
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	// The fake transport records invocations, returns only an HTTP status and
	// sees the same data-file and header-file arguments as curl.
	transport := `#!/bin/sh
printf '%s\n' "$@" >> calls
if [ -n "${RUN_DURING_SEND:-}" ] && [ ! -e completed-during-send ]; then
    "$RUN_DURING_SEND" true || exit 1
    touch completed-during-send
fi
printf %s "$HTTP_STATUS"
`
	if err := os.WriteFile(filepath.Join(dir, "curl"), []byte(transport), 0700); err != nil {
		t.Fatal(err)
	}
	header := filepath.Join(dir, "auth.header")
	if err := os.WriteFile(header, []byte("Authorization: Bearer private-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(code string) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "./run-with-report", "sh", "-c",
			`printf 'private stdout\n'; printf 'private stderr\n' >&2; exit "$1"`, "_", code)
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if (code == "0" && err != nil) || (code == "37" && (!errors.As(err, &exit) || exit.ExitCode() != 37)) {
			t.Fatalf("payload result: %v", err)
		}
		if string(out) != "private stdout\nprivate stderr\n" {
			t.Fatalf("payload streams changed: %q", out)
		}
	}
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	run("37")
	initial := read("terminal.pending")
	var failed, started map[string]string
	if err := json.Unmarshal([]byte(initial), &failed); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(read("running.pending")), &started); err != nil {
		t.Fatal(err)
	}
	if len(failed) != 4 || len(started) != 3 || failed["status"] != "failed" || started["status"] != "running" ||
		failed["run_id"] == "" || failed["run_id"] != started["run_id"] || failed["started_at"] != started["started_at"] || failed["completed_at"] == "" {
		t.Fatalf("unexpected report pair: %v %v", started, failed)
	}
	if strings.Contains(initial, "private") {
		t.Fatalf("payload output or credential in report: %s", initial)
	}
	if _, err := os.Stat(filepath.Join(dir, "calls")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("payload invoked the transport: %v", err)
	}
	send := func(status string) error {
		t.Helper()
		t.Setenv("HTTP_STATUS", status)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, "./send-reports", "https://inventory.example/api/automations/42/runs", header)
		out, err := cmd.CombinedOutput()
		if len(out) > 0 {
			t.Fatalf("unexpected sender output: %q", out)
		}
		return err
	}
	if err := send("401"); err == nil || read("terminal.sending") != initial {
		t.Fatal("revoked credential lost the pending report")
	}
	if err := send("200"); err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(read("calls"), "\n")
	if strings.Contains(strings.Join(calls, " "), "private-token") || !slices.Contains(calls, "@"+header) {
		t.Fatalf("unexpected credential argument: %v", calls)
	}
	for _, name := range []string{"running.sending", "terminal.sending"} {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("acknowledged %s still queued: %v", name, err)
		}
	}
	run("0")
	if !strings.Contains(read("terminal.pending"), `"status":"success"`) {
		t.Fatal("successful payload missing terminal report")
	}
	// The simulated HTTP call holds the sender lock while another invocation
	// of the payload runs to completion. No clock or network delay is needed.
	wrapper, err := filepath.Abs("run-with-report")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUN_DURING_SEND", wrapper)
	if err := send("201"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "completed-during-send")); err != nil {
		t.Fatal("payload could not complete during a delivery:", err)
	}
	t.Setenv("ALMANAUT_REPORT_DIR", filepath.Join(dir, "missing"))
	run("0")
	run("37")
}

func TestPayloadReceivesOriginalExportedVariables(t *testing.T) {
	for _, reporting := range []string{"enabled", "unavailable", "unset"} {
		t.Run(reporting, func(t *testing.T) {
			dir := t.TempDir()
			switch reporting {
			case "enabled":
				t.Setenv("ALMANAUT_REPORT_DIR", dir)
			case "unavailable":
				t.Setenv("ALMANAUT_REPORT_DIR", filepath.Join(dir, "missing"))
			case "unset":
				t.Setenv("ALMANAUT_REPORT_DIR", "")
				if err := os.Unsetenv("ALMANAUT_REPORT_DIR"); err != nil {
					t.Fatal(err)
				}
			}
			// Exercise all names used for bookkeeping, including those that
			// only the report writer needs. Include whitespace and empty values.
			for name, value := range map[string]string{
				"run_id": "original id", "started": "original\nstart", "tmp": "original temporary name",
				"completed": "", "status": "original status", "result": "original result",
				"queue_report":    "caller variable",
				"ALMANAUT_RUN_ID": "reserved by caller", "ALMANAUT_REPORT_STARTED": "also exported",
			} {
				t.Setenv(name, value)
			}
			args := []string{"sh", "-c", `printf '%s\0' "$run_id" "$started" "$tmp" "$completed" "$status" "$result" "$queue_report" "$ALMANAUT_RUN_ID" "$ALMANAUT_REPORT_STARTED" "${ALMANAUT_REPORT_DIR+present}" "$ALMANAUT_REPORT_DIR" "$@"`, "payload", "", "two words", "*", "-x"}
			want, err := exec.CommandContext(t.Context(), args[0], args[1:]...).Output()
			if err != nil {
				t.Fatal(err)
			}
			got, err := exec.CommandContext(t.Context(), "./run-with-report", args...).Output()
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != string(want) {
				t.Fatalf("wrapped payload received different exports or arguments with reporting %s", reporting)
			}
		})
	}
}
