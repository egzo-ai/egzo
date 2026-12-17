package hub

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hashicorp/yamux"

	"github.com/egzo-ai/egzo/hub/internal/store"
	"github.com/egzo-ai/egzo/internal/hublink"
)

func testYamuxConfig() *yamux.Config {
	c := yamux.DefaultConfig()
	c.LogOutput = io.Discard
	c.EnableKeepAlive = false
	return c
}

// slowProofWrite holds the link's send loop after the proof frame is on the wire, as a busy machine does: the frame has reached the hub,
// but the link has not yet been told its write is done.
type slowProofWrite struct {
	net.Conn
	delay time.Duration
	fired *atomic.Int64
}

func (c slowProofWrite) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err == nil && bytes.HasPrefix(p, []byte(`{"Signature"`)) {
		c.fired.Add(1)
		time.Sleep(c.delay)
	}
	return n, err
}

// A revoked link that dials again must hear that it was revoked, with why. Closing right after the last verdict can shut the session
// down while the link's proof write is still completing, and the link then reports an unreachable hub instead of its revocation.
func TestARevokedKeyAlwaysHearsWhyItWasTurnedAway(t *testing.T) {
	r := newRig(t)
	const hubAddress = "https://hub.example.org"
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, code, err := r.hub.CreateLinkCode(ctx, r.operator())
	if err != nil {
		t.Fatal(err)
	}
	reg, err := r.store.RedeemLinkCode(ctx, code, store.Registration{Key: public, Name: "web", Host: "laptop"}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.Revoke(ctx, reg.ID, "the laptop was stolen"); err != nil {
		t.Fatal(err)
	}

	const rounds = 20
	lost := 0
	var fired atomic.Int64
	for i := 0; i < rounds; i++ {
		a, b := net.Pipe()
		conf := testYamuxConfig()
		linkSession, err := yamux.Client(slowProofWrite{Conn: a, delay: 20 * time.Millisecond, fired: &fired}, conf)
		if err != nil {
			t.Fatal(err)
		}
		hubSession, err := yamux.Server(b, conf)
		if err != nil {
			t.Fatal(err)
		}
		type heard struct {
			verdict hublink.Verdict
			err     error
		}
		got := make(chan heard, 1)
		go func() {
			defer linkSession.Close()
			stream, err := linkSession.OpenStream()
			if err != nil {
				got <- heard{err: err}
				return
			}
			lines := hublink.NewLines(stream)
			if err := lines.Write(hublink.Hello{Protocol: hublink.Version, Project: "web", Key: public, Features: hublink.Features}); err != nil {
				got <- heard{err: err}
				return
			}
			var greeting hublink.Greeting
			if err := lines.Read(&greeting); err != nil {
				got <- heard{err: err}
				return
			}
			if err := lines.Write(hublink.Proof{Signature: ed25519.Sign(private, hublink.Signed(hubAddress, greeting.Nonce, public, ""))}); err != nil {
				got <- heard{err: err}
				return
			}
			var verdict hublink.Verdict
			err = lines.Read(&verdict)
			got <- heard{verdict: verdict, err: err}
		}()

		peer, err := hublink.Handshake(context.Background(), hubSession, hubAddress)
		if err != nil {
			t.Fatalf("round %d: handshake: %v", i, err)
		}
		_ = r.hub.Link(ctx, peer.Hello, peer.Code, peer)
		var result heard
		select {
		case result = <-got:
		case <-time.After(5 * time.Second):
			t.Fatalf("round %d: the link heard nothing", i)
		}
		_ = hubSession.Close()
		_ = linkSession.Close()
		if result.err != nil || result.verdict.State != hublink.StateRevoked || result.verdict.Message != "the laptop was stolen" {
			lost++
		}
	}
	if fired.Load() == 0 {
		t.Fatal("the slower proof write never fired: the test no longer exercises the race")
	}
	if lost != 0 {
		t.Errorf("%d of %d revoked verdicts were lost", lost, rounds)
	}
}
