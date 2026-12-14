// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (C) Neopeak Internet Solutions inc.

package stack

import (
	"errors"
	"testing"
)

func TestAnHTTPAnswerFromASidecarIsADefiniteRefusal(t *testing.T) {
	err := sidecarError("control sidecar", "Error: POST /v1/jobs/x/approved: 409 Conflict: job was denied", "POST", "/v1/jobs/x/approved")
	if !IsSidecarRefusal(err) || SidecarStatus(err) != 409 {
		t.Fatalf("409 answer = %v (refusal %v, status %d)", err, IsSidecarRefusal(err), SidecarStatus(err))
	}
	if got := err.Error(); got != "control sidecar: Error: POST /v1/jobs/x/approved: 409 Conflict: job was denied" {
		t.Errorf("error text = %q", got)
	}
	server := sidecarError("proxy sidecar", "Error: POST /jobs: 503 Service Unavailable: busy", "POST", "/jobs")
	if IsSidecarRefusal(server) || SidecarStatus(server) != 503 {
		t.Errorf("503 answer = %v (refusal %v, status %d)", server, IsSidecarRefusal(server), SidecarStatus(server))
	}
	transport := sidecarError("control sidecar", "Error: Post \"http://sidecar/v1/jobs/x/state\": dial unix /state/operator.sock: no such file", "GET", "/v1/jobs/x/state")
	if IsSidecarRefusal(transport) || SidecarStatus(transport) != 0 {
		t.Errorf("transport error = %v (refusal %v, status %d)", transport, IsSidecarRefusal(transport), SidecarStatus(transport))
	}
	var refusal *SidecarError
	if !errors.As(err, &refusal) {
		t.Error("the typed refusal was lost")
	}
}
