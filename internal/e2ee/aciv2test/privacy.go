package aciv2test

import (
	"bytes"
	"log/slog"
	"testing"
)

// CheckReceiptLogs runs inside an isolated TLS test process. The logger
// serializes writes. Check the buffer after the probe and relay have stopped.
func CheckReceiptLogs(t *testing.T) {
	t.Helper()
	var buf bytes.Buffer
	original := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() {
		slog.SetDefault(original)
		for _, marker := range []string{"rcpt-1", "rcpt-wrong-body", "private_receipt_member"} {
			if bytes.Contains(buf.Bytes(), []byte(marker)) {
				t.Error("receipt identifier or unknown member reached diagnostics")
			}
		}
	})
}
