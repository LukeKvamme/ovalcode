package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

func TestWriteStartTimeoutRecovery(t *testing.T) {
	err := fmt.Errorf("start workspace sandbox: %w", &sandbox.StartTimeoutError{
		SandboxName: "ovalcode-ui-tweaks-direct-test",
		StatusCode:  http.StatusGatewayTimeout,
		DaemonHint:  "daemon.log: ProxyCAInstallUnconfirmed",
		Err:         context.DeadlineExceeded,
	})
	var out bytes.Buffer
	if !writeStartTimeoutRecovery(&out, err) {
		t.Fatal("expected typed timeout recovery guidance")
	}
	for _, want := range []string{
		"ovalcode-ui-tweaks-direct-test",
		"ProxyCAInstallUnconfirmed",
		"Retry `oval`",
		"`sbx daemon restart`",
		"stops ALL local sandboxes",
		"`oval --reset-sandbox`",
		"host files are not deleted",
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("startup guidance missing %q:\n%s", want, out.String())
		}
	}

	out.Reset()
	if writeStartTimeoutRecovery(&out, fmt.Errorf("ordinary failure")) || out.Len() != 0 {
		t.Fatalf("ordinary error should not print timeout recovery: %q", out.String())
	}
}
