package transport

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"
)

type nativeDialogs struct {
	fakeDialogService
	UploadPicker
}

func TestNativeUploadPicker(t *testing.T) {
	ws := newHostServer(t)
	ws.SetDialogService(&nativeDialogs{UploadPicker: ws})
	conn := attachClient(t, ws)
	defer conn.Close() //nolint:errcheck
	other := attachClient(t, ws)
	defer other.Close() //nolint:errcheck
	path := seedFile(t, "chosen.bin", 7)
	schema := loadSchema(t, "host.request.schema.json")
	for i, outcome := range []string{"ok", "cancelled", "forged", "abandoned"} {
		id := 100 + i
		writeRequest(t, conn, "dialog.openFileForUpload", nil, id)
		params := readNotification(t, conn, "host.request", wantWithin)
		validateJSON(t, schema, params, "upload picker request")
		var req hostRequestWire
		if err := json.Unmarshal(params, &req); err != nil {
			t.Fatal(err)
		}
		if req.Capability != "dialog.upload" {
			t.Fatal(req.Capability)
		}
		attrs := map[string]string{"uploadRequest": req.RequestID}
		send := func() error { return ws.UploadSources().Dropped(t.Context(), []string{path}, attrs) }
		reply := map[string]any{"requestId": req.RequestID, "outcome": "cancelled"}
		if raw := jsonrpcCall(t, other, "host.resolved", reply); !bytes.Contains(raw, []byte(`"error"`)) {
			t.Fatalf("another window answered the picker: %s", raw)
		}
		if outcome == "ok" || outcome == "abandoned" {
			if err := send(); err != nil {
				t.Fatal(err)
			}
			if send() == nil {
				t.Fatal("accepted a duplicate selection")
			}
		}
		if outcome == "ok" || outcome == "forged" {
			reply["outcome"] = "ok"
		}
		if outcome == "forged" {
			reply["path"] = path
		}
		resolveHost(t, conn, reply)
		raw, err := awaitFrame(conn, time.Now().Add(wantWithin), isResponseTo(id))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(raw, []byte(filepath.Dir(path))) {
			t.Fatalf("source directory exposed: %s", raw)
		}
		var r struct {
			Pick SourcePick       `json:"result"`
			Err  *jsonrpcErrorObj `json:"error"`
		}
		if err := json.Unmarshal(raw, &r); err != nil {
			t.Fatal(err)
		}
		switch outcome {
		case "ok":
			if r.Err != nil || r.Pick.Name != "chosen.bin" || r.Pick.Size != 7 || r.Pick.LocalPath != "" {
				t.Fatalf("%s", raw)
			}
			src, ok := ws.UploadSources().Claim(r.Pick.Ticket)
			if !ok {
				t.Fatal("no ticket")
			}
			_ = src.File.Close()
			if _, ok := ws.UploadSources().Claim(r.Pick.Ticket); ok {
				t.Fatal("ticket reused")
			}
		case "forged":
			if r.Err == nil || r.Pick != (SourcePick{}) {
				t.Fatal("renderer supplied a source")
			}
		default:
			if r.Err != nil || r.Pick != (SourcePick{}) {
				t.Fatalf("%s", raw)
			}
		}
		if send() == nil || ws.UploadSources().Len() != 0 {
			t.Fatal("late or leaked ticket")
		}
	}
}
