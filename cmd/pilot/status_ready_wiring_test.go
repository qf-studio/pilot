package main

import (
	"os"
	"strings"
	"testing"
)

// TestStatusStartingMarkReadyAfterLastSource is a GH-7092 tripwire: the
// state answer says "starting": true until the start code calls MarkReady.
// In polling mode the call must come after the admission and billing sources
// (the last sources of /api/v1/status), and the gateway mode must call it too,
// or the mark stays true for ever.
//
// mutation pin: remove the call gwServer.MarkReady() from runPollingMode ->
// this test fails.
func TestStatusStartingMarkReadyAfterLastSource(t *testing.T) {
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
	readyAt := find("gwServer.MarkReady()")
	for _, call := range []string{"gwServer.SetAdmissionStatusSource(", "gwServer.SetBillingOverrideSource("} {
		if at := find(call); at > readyAt {
			t.Errorf("runPollingMode calls %s after gwServer.MarkReady — mark the state answer ready after the last source", call)
		}
	}

	// Gateway mode: the code outside runPollingMode builds the server with
	// pilot.New and reaches it through p.Gateway().
	rest := src[:start] + src[start+1+len(body):]
	gwReady := strings.Index(rest, "p.Gateway().MarkReady()")
	if gwReady < 0 {
		t.Fatal("the gateway mode never calls p.Gateway().MarkReady() — its state answer would say starting: true for ever")
	}
	for _, call := range []string{"p.Gateway().SetAdmissionStatusSource(", "p.Gateway().SetBillingOverrideSource("} {
		if at := strings.Index(rest, call); at < 0 || at > gwReady {
			t.Errorf("the gateway mode calls %s after p.Gateway().MarkReady() (or not at all)", call)
		}
	}
}
