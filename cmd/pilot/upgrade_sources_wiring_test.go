package main

import (
	"os"
	"strings"
	"testing"
)

// TestUpgradeSourcesSetBeforeGatewayStart is a GH-7070 tripwire: polling mode
// must set the two upgrade sources of the gateway before the server starts to
// listen. Set after the start, GET /api/v1/status says "off" and the control
// route upgrade answers 501 until the start code reaches them (about one
// minute on the founder box, after the adapter checks and the recovery).
//
// mutation pin: move the two calls after the go func that runs
// gwServer.Start -> this test fails.
func TestUpgradeSourcesSetBeforeGatewayStart(t *testing.T) {
	content, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("read main.go: %v", err)
	}
	src := string(content)
	start := strings.Index(src, "\nfunc runPollingMode(")
	if start < 0 {
		t.Fatal("main.go has no func runPollingMode")
	}
	body := src[start+1:]
	if end := strings.Index(body, "\nfunc "); end >= 0 {
		body = body[:end]
	}

	find := func(call string) int {
		t.Helper()
		if n := strings.Count(body, call); n != 1 {
			t.Fatalf("runPollingMode holds %q %d times, want 1", call, n)
		}
		return strings.Index(body, call)
	}
	startAt := find("gwServer.Start(ctx)")
	for _, call := range []string{"gwServer.SetUpgradeStatusSource(", "gwServer.SetUpgradeRequestSource("} {
		if at := find(call); at > startAt {
			t.Errorf("runPollingMode calls %s after gwServer.Start — set it before the gateway listens", call)
		}
	}
}
