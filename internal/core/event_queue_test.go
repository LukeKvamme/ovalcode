package core

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/LukeKvamme/ovalcode/internal/config"
	"github.com/LukeKvamme/ovalcode/internal/llm"
	"github.com/LukeKvamme/ovalcode/internal/sandbox"
)

func newEventQueueTestEngine(t *testing.T) *Engine {
	t.Helper()
	cfg, err := config.Load(t.TempDir(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	provider := &scriptedProvider{
		profile: config.ModelProfile{Dialect: config.DialectOllama, Model: "event-queue-test"},
		turns: [][]llm.StreamEvent{{
			{Type: llm.EventDone, StopReason: "stop"},
		}},
	}
	eng, err := NewEngine(Options{
		Config:          cfg,
		SandboxProvider: sandbox.NewMockProvider(),
		LLMFactory: func(string, config.ModelProfile) (llm.Provider, error) {
			return provider, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	return eng
}

func shutdownEventQueueTestEngine(t *testing.T, eng *Engine) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- eng.Shutdown(ctx) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Shutdown returned an error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("Shutdown deadlocked")
	}
}

func TestEngineShutdownWithoutBacklogPumpClosesEvents(t *testing.T) {
	eng := newEventQueueTestEngine(t)
	shutdownEventQueueTestEngine(t, eng)
	if _, ok := <-eng.events; ok {
		t.Fatal("expected Events channel to close when no backlog pump exists")
	}
}

func TestEngineShutdownWithIdleBacklogPump(t *testing.T) {
	eng := newEventQueueTestEngine(t)

	// Fill the public channel without a receiver, then add one more event to start the pump.
	for i := 0; i < cap(eng.events); i++ {
		eng.emit(TextDeltaEvent{Text: fmt.Sprintf("fill-%04d ", i)})
	}
	eng.emit(TextDeltaEvent{Text: "backlog"})

	eng.eventMu.Lock()
	pumpOn := eng.eventPumpOn
	eng.eventMu.Unlock()
	if !pumpOn {
		t.Fatal("expected overflow to start the backlog pump")
	}

	// Drain exactly the original channel contents. The pump now has an empty queue and is
	// idle on eventWake; Shutdown must wake and join it rather than wait forever.
	for i := 0; i < cap(eng.events); i++ {
		<-eng.events
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		eng.eventMu.Lock()
		queueEmpty := len(eng.eventQueue) == 0
		pumpActive := eng.eventPumpActive
		eng.eventMu.Unlock()
		if queueEmpty && !pumpActive {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("backlog pump did not become idle")
		}
		<-eng.events
	}

	shutdownEventQueueTestEngine(t, eng)
}

func TestEngineShutdownWithUnreadBacklog(t *testing.T) {
	eng := newEventQueueTestEngine(t)

	for i := 0; i < cap(eng.events)+100; i++ {
		eng.emit(TextDeltaEvent{Text: fmt.Sprintf("unread-%04d ", i)})
	}
	// No receiver: the pump is blocked sending to a full channel. eventStop must unblock it
	// before events is closed, avoiding both a deadlock and send-on-closed-channel panic.
	shutdownEventQueueTestEngine(t, eng)
}

func TestEngineRepeatedBurstDrainCycles(t *testing.T) {
	eng := newEventQueueTestEngine(t)
	defer shutdownEventQueueTestEngine(t, eng)

	for cycle := 0; cycle < 100; cycle++ {
		const count = 400
		var want strings.Builder
		for i := 0; i < count; i++ {
			tok := fmt.Sprintf("C%03d-T%04d ", cycle, i)
			want.WriteString(tok)
			eng.emit(TextDeltaEvent{Text: tok})
		}
		eng.emit(InfoEvent{Message: fmt.Sprintf("cycle-%03d", cycle)})

		var got strings.Builder
		timeout := time.After(5 * time.Second)
		for {
			select {
			case ev := <-eng.events:
				switch e := ev.(type) {
				case TextDeltaEvent:
					got.WriteString(e.Text)
				case InfoEvent:
					if e.Message != fmt.Sprintf("cycle-%03d", cycle) {
						t.Fatalf("cycle %d received out-of-order event %q", cycle, e.Message)
					}
					if got.String() != want.String() {
						t.Fatalf("cycle %d mismatch: got %d bytes, want %d", cycle, got.Len(), want.Len())
					}
					goto nextCycle
				}
			case <-timeout:
				t.Fatalf("cycle %d stranded queued events", cycle)
			}
		}
	nextCycle:
	}
}

func TestEngineBacklogPreservesControlEventOrder(t *testing.T) {
	eng := newEventQueueTestEngine(t)
	defer shutdownEventQueueTestEngine(t, eng)

	const tokens = 600
	var wantBefore, wantAfter strings.Builder
	for i := 0; i < cap(eng.events); i++ {
		// Use a different delta kind for fill so coalescing cannot merge it with the
		// TextDeltaEvent sequence whose exact ordering this test asserts.
		eng.emit(ThinkingDeltaEvent{Text: "buffer "})
	}
	for i := 0; i < tokens; i++ {
		tok := fmt.Sprintf("T%04d ", i)
		wantBefore.WriteString(tok)
		eng.emit(TextDeltaEvent{Text: tok})
	}
	eng.emit(InfoEvent{Message: "control-boundary"})
	for i := 0; i < tokens; i++ {
		tok := fmt.Sprintf("U%04d ", i)
		wantAfter.WriteString(tok)
		eng.emit(TextDeltaEvent{Text: tok})
	}
	eng.emit(TurnFinishedEvent{TurnID: 7, StopReason: "stop"})

	var gotBefore, gotAfter strings.Builder
	var sawBoundary, sawFinished bool
	timeout := time.After(5 * time.Second)
	for !sawFinished {
		select {
		case ev := <-eng.events:
			switch e := ev.(type) {
			case ThinkingDeltaEvent:
				// Deliberate channel-fill prefix; ignore it.
			case TextDeltaEvent:
				if sawBoundary {
					gotAfter.WriteString(e.Text)
				} else {
					gotBefore.WriteString(e.Text)
				}
			case InfoEvent:
				if e.Message != "control-boundary" {
					t.Fatalf("unexpected info event: %+v", e)
				}
				if sawBoundary {
					t.Fatal("duplicate control boundary")
				}
				if gotBefore.String() != wantBefore.String() {
					t.Fatalf("pre-boundary deltas mismatch: got %d bytes, want %d", gotBefore.Len(), wantBefore.Len())
				}
				sawBoundary = true
			case TurnFinishedEvent:
				if !sawBoundary {
					t.Fatal("TurnFinishedEvent overtook the control boundary")
				}
				if e.TurnID != 7 {
					t.Fatalf("unexpected turn finish: %+v", e)
				}
				sawFinished = true
			}
		case <-timeout:
			t.Fatal("timed out waiting for ordered backlog delivery")
		}
	}
	if gotAfter.String() != wantAfter.String() {
		t.Fatalf("post-boundary delta order/content mismatch: got %d bytes, want %d", gotAfter.Len(), wantAfter.Len())
	}
}
