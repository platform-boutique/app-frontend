package main

import (
	"testing"
	"time"

	"frontend/internal/obs"
)

// P1-15: SIGTERM must not cut a request in flight. The longest page is placing an order: session 1 s, PlaceOrder
// (checkoutTimeout), recommendations 2 x backendTimeout, navigation 1 s (P1-10, section 4.2). The drain covers it and
// the whole shutdown fits the terminationGracePeriodSeconds that docs/kubernetes.md and docs/operations.md ask of the
// pod: preStop sleep, drain, telemetry flush and a margin. Change them together.
func TestShutdownBudgets(t *testing.T) {
	const (
		documentedGrace = 36 * time.Second // docs/kubernetes.md
		preStop         = 5 * time.Second  // the chart's default sleep
		margin          = 2 * time.Second
		sessionLookup   = time.Second
		navigation      = time.Second
	)
	longestPage := sessionLookup + checkoutTimeout + 2*backendTimeout + navigation
	if longestPage != 23*time.Second {
		t.Errorf("the place-order page can take %s, the documentation says 23 s", longestPage)
	}
	if drainTimeout < longestPage {
		t.Errorf("drainTimeout %s is shorter than the longest page (%s)", drainTimeout, longestPage)
	}
	if worst := preStop + drainTimeout + obs.DefaultShutdownTimeout + margin; worst > documentedGrace {
		t.Errorf("worst-case shutdown %s exceeds the documented grace period %s", worst, documentedGrace)
	}
	if drainTimeout >= 30*time.Second {
		t.Errorf("drainTimeout %s is not below the server's 30 s WriteTimeout: it would wait for nothing", drainTimeout)
	}
}
