package transport

// notify.toast — the toast sink's wire half (nocx-c6ef, plan D2). The sink
// lives in internal/notify and hands the event to a port; this is the
// implementation of that port, and these tests drive it through the real
// socket.

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gorilla/websocket"
	"github.com/shady2k/nocx/internal/assistant"
	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/notify"
)

func newToastWS(t *testing.T) (*WSServer, *websocket.Conn) {
	t.Helper()
	logger := log.NewSlogAdapter(nil)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })
	conn := connectWS(t, ws)
	t.Cleanup(func() { _ = conn.Close() })
	// A dial that has returned is not yet a client: the server registers the
	// connection on its own goroutine, and Toast answers "unavailable" when
	// it finds none registered. Wait on the registration -- the observable --
	// rather than on a duration, or this passes on a quiet machine and fails
	// in the container under load, which is exactly what it did.
	waitForConns(t, ws, 1)
	return ws, conn
}

func TestNotifyToast_OverTheWireConformsToContract(t *testing.T) {
	schema := loadSchema(t, "notify.toast.schema.json")
	ws, conn := newToastWS(t)

	err := ws.Toast(context.Background(), notify.Event{
		SessionID: "s1", Title: "deploy failed", Body: "exit status 1",
		Level: notify.LevelWarning,
	})
	if err != nil {
		t.Fatalf("Toast: %v", err)
	}

	params := readNotification(t, conn, "notify.toast", wantWithin)
	validateJSON(t, schema, params, "notify.toast params")
	var got notifyToastParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	if got.Title != "deploy failed" || got.Body != "exit status 1" || got.Level != "warning" {
		t.Errorf("notify.toast params = %+v, want the event's title, body and level", got)
	}
}

// A REFUSAL CARRIES ITS CODE, NOT ONLY ITS PROSE (nocx-e6kmg.48). The sentence
// in body is English this process minted and no catalogue can reach it, so the
// refusal travels as the two halves of one code and the renderer writes the
// words in the reader's language. This drives the real socket because that is
// the only place the pair is proven to survive the encoding.
func TestNotifyToast_CarriesTheRefusalCodeOverTheWire(t *testing.T) {
	schema := loadSchema(t, "notify.toast.schema.json")
	ws, conn := newToastWS(t)

	denial := &notify.Denial{Decision: "refuse", Reason: string(assistant.DenialFloor)}
	if err := ws.Toast(context.Background(), notify.Event{
		Title: "Server panel operation denied", Body: "The operation accesses a resource outside this panel's allowed boundary.",
		Level: notify.LevelWarning, Denial: denial,
	}); err != nil {
		t.Fatalf("Toast: %v", err)
	}

	params := readNotification(t, conn, "notify.toast", wantWithin)
	validateJSON(t, schema, params, "notify.toast params")
	var got notifyToastParams
	if err := json.Unmarshal(params, &got); err != nil {
		t.Fatalf("unmarshal params: %v", err)
	}
	if got.Denial == nil || got.Denial.Decision != "refuse" || got.Denial.Reason != "floor" {
		t.Errorf("denial = %+v, want refuse/floor", got.Denial)
	}
}

// Every code the backend can emit has a place in the contract, and the two
// lists are the SAME list: a code added to the producer without a schema entry
// would be a code no renderer could translate, and a schema entry the producer
// never sends would be a sentence nothing says. The producer's list is read
// from the producer — a list re-spelled here would keep passing after a code
// was added, which is the drift this test exists to catch.
func TestNotifyToast_DenialReasonsMatchTheContract(t *testing.T) {
	produced := assistant.DenialCodes()
	// The schema's list, read from the file rather than from a compiled
	// validator: the enum ITSELF is the claim under test.
	raw, err := os.ReadFile(filepath.Join(contractDir, "notify.toast.schema.json"))
	if err != nil {
		t.Fatalf("read contract: %v", err)
	}
	var schema struct {
		Properties struct {
			Denial struct {
				Properties struct {
					Reason struct {
						Enum []string `json:"enum"`
					} `json:"reason"`
				} `json:"properties"`
			} `json:"denial"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("unmarshal contract: %v", err)
	}
	declared := schema.Properties.Denial.Properties.Reason.Enum

	inSchema := make(map[string]bool, len(declared))
	for _, reason := range declared {
		inSchema[reason] = true
	}
	producedSet := make(map[string]bool, len(produced))
	for _, code := range produced {
		producedSet[string(code)] = true
		if !inSchema[string(code)] {
			t.Errorf("the producer can emit %q, which the contract does not declare", code)
		}
	}
	for _, reason := range declared {
		if !producedSet[reason] {
			t.Errorf("the contract declares %q, which the producer cannot emit", reason)
		}
	}
	if len(declared) != len(produced) {
		t.Fatalf("contract declares %d reasons, the producer has %d", len(declared), len(produced))
	}

	// And every one of them survives the wire in a payload the schema accepts.
	compiled := loadSchema(t, "notify.toast.schema.json")
	for _, code := range produced {
		t.Run(string(code), func(t *testing.T) {
			// The decision half travels as `refuse` for every policy answer; a
			// resubmitted operation id is the contract's `conflict`.
			decision := "refuse"
			if code == assistant.DenialDuplicate {
				decision = "conflict"
			}
			body, err := json.Marshal(toastParamsFor(notify.Event{
				Title: "Server panel operation denied", Body: "prose", Level: notify.LevelWarning,
				Denial: &notify.Denial{Decision: decision, Reason: string(code)},
			}))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			validateJSON(t, compiled, body, "notify.toast DTO ("+string(code)+")")
		})
	}
}

// A toast a program asked for carries no code at all: an OSC 9 sequence is the
// program's own text, and nocx inventing a reason for it would be a second
// vocabulary for something nocx did not decide.
func TestNotifyToast_ProgramToastCarriesNoDenial(t *testing.T) {
	raw, err := json.Marshal(toastParamsFor(notify.Event{Title: "build finished", Body: "", Level: notify.LevelInfo}))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	validateJSON(t, loadSchema(t, "notify.toast.schema.json"), raw, "notify.toast DTO (program toast)")
	if strings.Contains(string(raw), "denial") {
		t.Errorf("program toast = %s, want no denial", raw)
	}
}

// Every renderer attached to this backend sees it: the toast is a window-level
// surface, and a second window that missed it would be a window the
// notification never reached.
func TestNotifyToast_ReachesEveryAttachedRenderer(t *testing.T) {
	ws, first := newToastWS(t)
	second := connectWS(t, ws)
	t.Cleanup(func() { _ = second.Close() })
	waitForConns(t, ws, 2)

	if err := ws.Toast(context.Background(), notify.Event{Title: "build finished", Level: notify.LevelSuccess}); err != nil {
		t.Fatalf("Toast: %v", err)
	}

	for name, conn := range map[string]*websocket.Conn{"first client": first, "second client": second} {
		params := readNotification(t, conn, "notify.toast", wantWithin)
		var got notifyToastParams
		if err := json.Unmarshal(params, &got); err != nil {
			t.Fatalf("%s: unmarshal params: %v", name, err)
		}
		if got.Title != "build finished" {
			t.Errorf("%s: title = %q, want the event's", name, got.Title)
		}
	}
}

func TestNotifyToast_TargetsTheOwningRenderer(t *testing.T) {
	ws, owner := newToastWS(t)
	ws.connsMu.Lock()
	var ownerID uint64
	for conn := range ws.conns {
		ownerID = conn.id
	}
	ws.connsMu.Unlock()
	other := connectWS(t, ws)
	t.Cleanup(func() { _ = other.Close() })
	waitForConns(t, ws, 2)

	if err := ws.ToastToRenderer(t.Context(), ownerID, notify.Event{Title: "panel policy refusal"}); err != nil {
		t.Fatal(err)
	}
	if err := ws.Toast(t.Context(), notify.Event{Title: "both windows"}); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		conn  *websocket.Conn
		title string
	}{{owner, "panel policy refusal"}, {other, "both windows"}} {
		params := readNotification(t, check.conn, "notify.toast", wantWithin)
		var got notifyToastParams
		if err := json.Unmarshal(params, &got); err != nil || got.Title != check.title {
			t.Fatalf("first toast = %+v, %v, want %q", got, err, check.title)
		}
	}
}

// With no renderer attached there is no toast surface on this host right now,
// and the port says so with the same word the unavailable attention host uses
// — so the composition root's one exemption recognises it and the feed is not
// filled with a row per notification saying nobody was looking.
func TestNotifyToast_WithNoRendererAttachedReportsUnavailable(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	ws := NewWSServer(logger, newRegWithStub(logger))
	ctx := t.Context()
	if err := ws.Start(ctx); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { _ = ws.Stop(ctx) })

	err := ws.Toast(context.Background(), notify.Event{Title: "nobody is looking"})
	if !errors.Is(err, notify.ErrUnavailable) {
		t.Fatalf("Toast with no renderer = %v, want ErrUnavailable", err)
	}
}

// A cancelled invocation returns at once and presents nothing: the router
// imposes a finite deadline on every sink invocation and a sink must honour
// it (ADR-0029 §2.2).
func TestNotifyToast_HonoursACancelledContext(t *testing.T) {
	ws, _ := newToastWS(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := ws.Toast(ctx, notify.Event{Title: "too late"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Toast on a cancelled ctx = %v, want context.Canceled", err)
	}
}

// The level is a closed enum on the wire. An event that carries none — which
// no nocx-stamped event should, but the zero value exists — must still
// satisfy the contract rather than send "" and be refused by the renderer's
// generated type.
func TestNotifyToast_DTOConformsToContract(t *testing.T) {
	schema := loadSchema(t, "notify.toast.schema.json")
	for name, ev := range map[string]notify.Event{
		"a program's request": {Title: "", Body: "build finished", Level: notify.LevelInfo},
		"a warning":           {Title: "Not delivered", Body: "banner could not deliver it", Level: notify.LevelWarning},
		"danger":              {Title: "vault sealed", Body: "", Level: notify.LevelDanger},
		"success":             {Title: "deploy", Body: "to staging", Level: notify.LevelSuccess},
		"no level at all":     {Title: "unstamped", Body: ""},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := json.Marshal(toastParamsFor(ev))
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			validateJSON(t, schema, raw, "notify.toast DTO ("+name+")")
		})
	}
}
