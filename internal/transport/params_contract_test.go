package transport

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shady2k/nocx/internal/log"
	"github.com/shady2k/nocx/internal/profile"
)

// paramsProbe is one invalid or valid payload with a short label safe for
// test names and failure messages. The payload itself can be hundreds of
// kilobytes, and printing it buried the failing test and its verdict under
// a wall of filler (nocx-xu9qn).
type paramsProbe struct {
	raw   []byte
	label string
}

const maxParamsProbeLabelBytes = 80

func newParamsProbe(raw []byte) paramsProbe {
	label := string(raw)
	if len(raw) > maxParamsProbeLabelBytes {
		label = fmt.Sprintf("%s…(len=%d)", raw[:maxParamsProbeLabelBytes], len(raw))
	}
	return paramsProbe{raw: raw, label: label}
}

func TestParamsContractsAgreeWithRegisteredValidators(t *testing.T) {
	server := NewWSServer(log.NewSlogAdapter(nil), newRegWithStub(log.NewSlogAdapter(nil)))
	registered := make(map[string]methodSpec)
	for method, spec := range server.methods {
		registered[method] = spec
	}

	entries, entriesErr := os.ReadDir(contractDir)
	if entriesErr != nil {
		t.Fatalf("read contracts dir: %v", entriesErr)
	}
	contracts := make(map[string]struct{})
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".params.schema.json") {
			continue
		}
		method := strings.TrimSuffix(name, ".params.schema.json")
		contracts[method] = struct{}{}
		if _, ok := registered[method]; !ok {
			t.Errorf("params contract %s has no registered method", name)
		}
	}

	invalid := []paramsProbe{
		newParamsProbe([]byte(`[]`)),
		newParamsProbe([]byte(`"scalar"`)),
		newParamsProbe([]byte(`true`)),
		newParamsProbe([]byte(`{"unknown":true}`)),
		newParamsProbe([]byte(`{"id":null,"body":null,"title":null,"query":null,"ids":null}`)),
		newParamsProbe([]byte(`{"id":123}`)),
		newParamsProbe([]byte(`{"body":123}`)),
		newParamsProbe([]byte(`{"title":123}`)),
		newParamsProbe([]byte(`{"query":123}`)),
		newParamsProbe([]byte(`{"ids":"not-an-array"}`)),
	}
	for _, probe := range []struct {
		field string
		size  int
	}{
		{field: "id", size: 129},
		{field: "body", size: 200001},
		{field: "title", size: 201},
		{field: "query", size: 1001},
	} {
		raw, marshalErr := json.Marshal(map[string]string{probe.field: strings.Repeat("x", probe.size)})
		if marshalErr != nil {
			t.Fatalf("marshal %s probe: %v", probe.field, marshalErr)
		}
		invalid = append(invalid, paramsProbe{
			raw:   raw,
			label: fmt.Sprintf("field %s size %d", probe.field, probe.size),
		})
	}
	idsProbe, idsErr := json.Marshal(map[string][]string{"ids": {strings.Repeat("x", 129)}})
	if idsErr != nil {
		t.Fatalf("marshal ids probe: %v", idsErr)
	}
	invalid = append(invalid, paramsProbe{
		raw:   idsProbe,
		label: "field ids element size 129",
	})
	valid := map[string][][]byte{
		"session.visibility": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","visible":false}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","visible":true}`),
		},
		"session.recoveryStatus": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","instanceId":"0123456789abcdef0123456789abcdef","sessionEpoch":1}`),
		},
		"session.historyPage": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","before":null,"limit":30}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","before":17,"limit":1}`),
		},
		// Structured input from the pane's own renderer. One probe per kind
		// THIS contract carries: the check below refuses a registered method
		// with no probes at all, and session.intent was registered without
		// them, so this method's own package failed its own gate.
		//
		// Three and not five, deliberately: the runtime's vocabulary is key,
		// text, paste, mouse and focus, and a click and a focus change are
		// input a person produced — but widening that enum is the frontend
		// half's change (nocx-zg3k3.3.1), and a probe whose kind this schema
		// does not carry would be rejected as a valid probe. When the two
		// kinds arrive, they bring their probes.
		"session.intent": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","accessEpoch":1,"kind":"key","payload":"RW50ZXI="}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","accessEpoch":1,"kind":"text","payload":"aGk="}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","accessEpoch":2,"kind":"paste","payload":"aGkKdGhlcmU="}`),
			// The two kinds that arrived with the widening (nocx-zg3k3.3.1):
			// a click and a focus change are input a person produced, and
			// sessionruntime has encoded both all along.
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","accessEpoch":1,"kind":"mouse","payload":"cHJlc3MgbGVmdCAyIDM="}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","accessEpoch":1,"kind":"focus","payload":"aW4="}`),
		},
		"notes.create": {
			[]byte(`{}`),
			[]byte(`{"body":"body"}`),
		},
		"notes.delete": {
			[]byte(`{"id":"note-1"}`),
		},
		"notes.get": {
			[]byte(`{"id":"note-1"}`),
		},
		"notes.list": {
			[]byte(`{}`),
		},
		"notes.search": {
			[]byte(`{}`),
			[]byte(`{"query":"term"}`),
		},
		"notes.update": {
			[]byte(`{"id":"note-1"}`),
			[]byte(`{"id":"note-1","body":"updated"}`),
		},
		"snippets.create": {
			[]byte(`{}`),
			[]byte(`{"title":"title","body":"body"}`),
		},
		"snippets.delete": {
			[]byte(`{"id":"snippet-1"}`),
		},
		"snippets.list": {
			[]byte(`{}`),
		},
		"snippets.reorder": {
			[]byte(`{}`),
			[]byte(`{"ids":[]}`),
		},
		"snippets.update": {
			[]byte(`{"id":"snippet-1"}`),
			[]byte(`{"id":"snippet-1","title":"title","body":"body"}`),
		},
		"app.about": {
			[]byte(`{}`),
		},
		// app.diagnostics takes nothing from the caller: it reads a bounded
		// record and the process facts (nocx-3an1s.1.8).
		"app.diagnostics": {
			[]byte(`{}`),
		},
		// serverpanel.bootstrap names the pane the panel is a view of
		// (ALX-3108): the reads go over THAT pane's connection, so a bootstrap
		// without a pane would be a page with no host to ask. The id is the
		// same opaque one ports.* accepts.
		"serverpanel.bootstrap": {
			[]byte(`{"sessionId":"s-1","module":"services"}`),
			[]byte(`{"sessionId":"s-1","module":"services","theme":"dark"}`),
			[]byte(`{"sessionId":"s-1","module":"services","theme":"light"}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","module":"services"}`),
		},
		"serverpanel.download": {
			[]byte(`{"action":"reserve","sessionId":"s-1","url":"http://127.0.0.1:52341/example","ticket":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`),
		},
		"serverpanel.close": {
			[]byte(`{"url":"http://127.0.0.1:52341/example"}`),
		},
		// operation.outcome asks what became of one mutation identity; the
		// identity is opaque text with a 128-byte bound (nocx-3an1s.2.11).
		"operation.outcome": {
			[]byte(`{"mutation":"m-1"}`),
			[]byte(`{"mutation":"0123456789abcdef0123456789abcdef"}`),
		},
		"backup.create": {
			[]byte(`{}`),
		},
		"backup.preview": {
			[]byte(`{"contents":"{}","strategy":"merge"}`),
		},
		"backup.restore": {
			[]byte(`{"contents":"{}","strategy":"replace","previewToken":"0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"}`),
		},
		"backup.saveToFile": {
			[]byte(`{"fileName":"backup.json","contents":"{}"}`),
		},
		"connections.passwordResolved": {
			[]byte(`{"requestId":"request-1","outcome":"cancelled"}`),
		},
		"connections.test": {
			[]byte(`{"profileId":"ssh:test:1"}`),
		},
		"connections.trustHostKey": {
			[]byte(`{"host":"host.example.com:22","key":"b2ZmZXJlZC1rZXktYmxvYg=="}`),
		},
		"connections.setIntegrationMethod": {
			[]byte(`{"fingerprint":"SHA256:abc","method":"raw"}`),
			[]byte(`{"fingerprint":"SHA256:abc","host":"host.example.com:22","method":"helper"}`),
		},
		// The connection editor's read and write of the host's integration
		// method (ADR-727g63tr decision 1). Auto is a valid WRITE because it
		// means "ask me again" — the absence of a record, not a fourth value —
		// and it is the whole answer a read can give for a host whose key
		// nobody has trusted.
		"connections.hostMode": {
			[]byte(`{"profileId":"ssh-1"}`),
		},
		"connections.setHostMode": {
			[]byte(`{"profileId":"ssh-1","mode":"auto"}`),
			[]byte(`{"profileId":"ssh-1","mode":"raw"}`),
			[]byte(`{"profileId":"ssh-1","mode":"helper"}`),
		},
		"dialog.openDirectory": {
			[]byte(`{}`),
		},
		"dialog.openFile": {
			[]byte(`{}`),
		},
		"dialog.openFileForUpload": {
			[]byte(`{}`),
		},
		"fs.complete": {
			[]byte(`{"text":"/tmp","cwd":"/"}`),
		},
		"groups.apply": {
			[]byte(`[{"id":"group:test:1","name":"group"}]`),
		},
		"groups.create": {
			[]byte(`{"name":"group"}`),
		},
		"groups.delete": {
			[]byte(`{"id":"group:test:1"}`),
		},
		"groups.impact": {
			[]byte(`{"deleteGroupId":"group:test:1"}`),
		},
		"groups.list": {
			[]byte(`{}`),
		},
		"groups.update": {
			[]byte(`{"id":"group:test:1","name":"group"}`),
		},
		"history.query": {
			[]byte(`{"scope":"pane","paneId":"pane-1"}`),
			[]byte(`{"scope":"everywhere"}`),
			[]byte(`{"scope":"directory","cwd":"/tmp"}`),
			[]byte(`{"scope":"host","host":""}`),
		},
		"history.status": {
			[]byte(`{}`),
		},
		// The checkout sweep's status asks nothing: the degrade was decided
		// before the transport started and cannot change under a connected
		// client, so `{}` is the only shape worth probing for a noParams()
		// method.
		"checkouts.status": {
			[]byte(`{}`),
		},
		"ledger.artifact": {
			[]byte(`{"id":"artifact-1"}`),
		},
		"ledger.bind": {
			[]byte(`{"envelope":{"id":"entry-1","sessionId":"session-1","cwd":"/tmp","kind":"shell","sensitivity":"normal","attemptId":"attempt-1"}}`),
		},
		"ledger.close": {
			[]byte(`{"envelope":{"id":"entry-1","sessionId":"session-1","cwd":"/tmp","kind":"shell","sensitivity":"normal"},"status":"success","facts":{"terminationReason":"completed"}}`),
		},
		"ledger.get": {
			[]byte(`{"id":"entry-1"}`),
		},
		"ledger.open": {
			[]byte(`{"envelope":{"id":"entry-1","sessionId":"session-1","cwd":"/tmp","kind":"shell","sensitivity":"normal"}}`),
		},
		"ledger.query": {
			[]byte(`{"scope":"everywhere"}`),
		},
		"lifecycle.abandonAttempt": {
			[]byte(`{"attemptId":"att-0123456789abcdef"}`),
		},
		"lifecycle.recoverAck": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","episodeId":"rec-0123456789abcdef0123456789abcdef"}`),
		},
		"lifecycle.submitAttempt": {
			[]byte(`{"domain":"domain-1","command":"echo hi","source":"user"}`),
		},
		"notify.bell": {
			[]byte(`{"sessionId":"session-1"}`),
		},
		"notify.catalogue": {
			[]byte(`{}`),
		},
		"notify.feed.markRead": {
			[]byte(`{}`),
		},
		"notify.feed.read": {
			[]byte(`{}`),
		},
		"notify.paneWorkFinished": {
			[]byte(`{"sessionId":"session-1"}`),
		},
		"notify.raise": {
			[]byte(`{"sessionId":"session-1","title":"title","body":"body"}`),
		},
		"policy.get": {
			[]byte(`{}`),
		},
		"policy.set": {
			[]byte(`{"policy":{}}`),
		},
		"policy.setRule": {
			[]byte(`{"rule":{"selector":{"exact":[["df","-h"]]},"decision":"permit"}}`),
			[]byte(`{"rule":{"id":"0123456789abcdef0123456789abcdef","selector":{"program":"df"},"decision":"refuse"}}`),
			[]byte(`{"rule":{"selector":{"exact":[["df","-h"]]},"decision":"permit"},"runs":"future"}`),
			[]byte(`{"rule":{"selector":{"exact":[["df","-h"]]},"decision":"permit"},"runs":"stop"}`),
		},
		"policy.forgetRule": {
			[]byte(`{"id":"0123456789abcdef0123456789abcdef"}`),
			[]byte(`{"id":"0123456789abcdef0123456789abcdef","runs":"ask"}`),
			[]byte(`{"id":"0123456789abcdef0123456789abcdef","runs":"stop"}`),
		},
		"policy.explain": {
			[]byte(`{"command":"df -h","effect":"observe"}`),
			[]byte(`{"command":"rm -rf /tmp/x","effect":"mutate-destructive"}`),
		},
		"policy.classify": {
			[]byte(`{"command":"df -h"}`),
			[]byte(`{"command":"sort -o /tmp/out /tmp/in"}`),
		},
		"ports.pause": {
			[]byte(`{"paneId":"pane-1","paused":false}`),
		},
		"ports.sample": {
			[]byte(`{"paneId":"pane-1"}`),
		},
		"ports.status": {
			[]byte(`{"paneId":"pane-1"}`),
		},
		"ports.visible": {
			[]byte(`{"paneId":"pane-1","visible":true}`),
		},
		"profiles.create": {
			[]byte(`{"name":"profile","type":"ssh","options":{"host":"host.example.com"}}`),
		},
		"profiles.delete": {
			[]byte(`{"id":"profile:test:1"}`),
		},
		"profiles.effective": {
			[]byte(`{"draft":{"group":"child","options":{"user":"deploy"}}}`),
			[]byte(`{"draft":{"options":{"host":""}}}`),
			[]byte(`{}`),
			[]byte(`{"ids":[]}`),
		},
		"profiles.list": {
			[]byte(`{}`),
		},
		"profiles.moveImpact": {
			[]byte(`{"profileIds":["profile:test:1"]}`),
		},
		"profiles.patch": {
			[]byte(`{"id":"profile:test:1"}`),
		},
		"profiles.tabbyExecute": {
			[]byte(`{"planToken":"0000000000000000000000000000000000000000000000000000000000000000"}`),
		},
		"profiles.tabbyPreview": {
			[]byte(`{"config":"profiles: []"}`),
		},
		"profiles.update": {
			[]byte(`{"id":"profile:test:1","name":"profile","type":"ssh","options":{"host":"host.example.com"}}`),
		},
		"roles.assign": {
			[]byte(`{"agentId":"pi","role":"answering","model":null}`),
		},
		"roles.list": {
			[]byte(`{"agentId":"pi"}`),
		},
		"session.signal": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","signal":"interrupt"}`),
		},
		"sessions.status": {
			[]byte(`{"profileIds":[]}`),
		},
		"settings.describe": {
			[]byte(`{}`),
		},
		"settings.getSnapshot": {
			[]byte(`{}`),
		},
		"settings.reset": {
			[]byte(`{"key":"clipboard.osc52Suppressed"}`),
		},
		"settings.secretDelete": {
			[]byte(`{"key":"secret.key"}`),
		},
		"settings.secretExists": {
			[]byte(`{"key":"secret.key"}`),
		},
		"settings.secretSet": {
			[]byte(`{"key":"secret.key","value":"secret"}`),
		},
		"settings.set": {
			[]byte(`{"key":"clipboard.osc52Suppressed","value":true}`),
		},
		"shell.commandNames": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		"shell.complete": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","cwd":"/tmp","line":"echo","pos":4}`),
		},
		"shell.footprint.helperPrune": {
			[]byte(`{"profileId":"profile-1","fingerprint":"SHA256:abc","path":"/home/pi/.nocx/helper/current"}`),
		},
		"shell.footprint.helperUninstall": {
			[]byte(`{"profileId":"profile-1","fingerprint":"SHA256:abc","path":"~/.nocx/helper"}`),
		},
		"shell.footprint.status": {
			[]byte(`{}`),
		},
		"shell.footprint.uninstall": {
			[]byte(`{"profileId":"profile-1"}`),
		},
		"shell.integrate": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		"shell.openUrl": {
			[]byte(`{"url":"https://example.com"}`),
		},
		// The heartbeat asks nothing and carries nothing: the client sends
		// `{}` (frontend/src/dispatcher.ts), which is the only shape worth
		// probing for a noParams() method.
		"transport.credit": {
			[]byte(`{}`),
		},
		"transport.ping": {
			[]byte(`{}`),
		},
		"tunnel.list": {
			[]byte(`{"connectionId":"11111111111111111111111111111111"}`),
		},
		"tunnel.open": {
			[]byte(`{"profileId":"profile-1","destination":"example.com:22"}`),
		},
		"tunnel.stop": {
			[]byte(`{"id":"0123456789abcdef0123456789abcdef"}`),
		},
		"uistate.get": {
			[]byte(`{}`),
		},
		"uistate.set": {
			[]byte(`{"sidebar":{"width":240},"activeTab":"tab-1","rail":{"items":[{"id":"services","visible":false}]}}`),
			// The panel's view and collapse are the TAB's (ADR-x7cvh8e1):
			// the document carries the width, and a sidebar with no width is
			// still an ordinary document (the backend clamps 0 to the default).
			// The rail is present and EMPTY, which is the untouched default
			// arrangement (nocx-y5jx1) — absence is a different thing and is
			// probed below.
			[]byte(`{"sidebar":{},"activeTab":"","rail":{"items":[]}}`),
		},
		"uistate.window.get": {
			[]byte(`{}`),
		},
		"uistate.window.observe": {
			[]byte(`{"width":1280,"height":800,"x":40,"y":60,"maximised":false,"fullScreen":false,"displays":"1:1920x1080p"}`),
		},
		"agent.approve": {
			[]byte(`{"runId":"run-1","attempt":1,"tool":"session.run","callId":"call-1","argHash":"hash","scope":"once"}`),
			[]byte(`{"runId":"run-1","attempt":1,"tool":"session.run","callId":"call-1","argHash":"hash","scope":"expand"}`),
		},
		"agent.ask": {
			[]byte(`{"askId":"ask-1","sessionId":"session-1","question":"What happened?","attachedContent":[{"itemId":"item-1","command":"echo hi","state":"exited"}],"cwd":"/tmp"}`),
			[]byte(`{"askId":"ask-2","sessionId":"session-1","question":"Show output","attachedContent":[{"itemId":"item-2","command":"printf hi","state":"running","start":0,"count":20}],"cwd":"/tmp"}`),
		},
		"agent.cancel": {
			[]byte(`{"runId":1}`),
		},
		"agent.laneInteractivity": {
			[]byte(`{"sessionId":"session-1","bufferKind":"normal"}`),
		},
		"agent.newChat": {
			[]byte(`{"sessionId":"session-1"}`),
			[]byte(`{"sessionId":"session-1","model":null}`),
			[]byte(`{"sessionId":"session-1","model":""}`),
			[]byte(`{"sessionId":"session-1","model":"provider/model"}`),
		},
		"agent.runResolved": {
			[]byte(`{"requestId":"request-1","outcome":"failed","error":"run failed"}`),
		},
		"agent.status": {
			[]byte(`{}`),
		},
		"api.collections.close": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef"}`),
		},
		"api.collections.create": {
			[]byte(`{"name":"Local"}`),
		},
		"api.collections.createFolder": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","name":"folder"}`),
		},
		"api.collections.list": {
			[]byte(`{}`),
		},
		"api.collections.open": {
			[]byte(`{"path":"/tmp"}`),
		},
		"api.environment.read": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"environments/dev.json"}`),
		},
		"api.environment.write": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"environments/dev.json","environment":{"name":"dev","values":{},"route":{"kind":"direct","profileId":"","insecureTls":false}}}`),
		},
		"api.folder.read": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"folder"}`),
		},
		"api.folder.write": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"folder","variables":[]}`),
		},
		"api.import.curl": {
			[]byte(`{"line":"curl https://example.com"}`),
		},
		"api.import.postman": {
			[]byte(`{"document":"{}","dest":"/tmp"}`),
		},
		"api.request.cancel": {
			[]byte(`{"token":"token-1"}`),
		},
		"rpc.cancel": {
			[]byte(`{"id":1}`),
			[]byte(`{"id":"request-1"}`),
		},
		"api.request.delete": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"requests/get.json"}`),
		},
		"api.request.move": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"requests/get.json","toRelPath":"requests/post.json"}`),
		},
		"api.request.read": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"requests/get.json"}`),
		},
		"api.request.scope": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"requests/get.json","envRelPath":"","variables":[]}`),
		},
		"api.request.send": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"requests/get.json","token":"token-1"}`),
		},
		"api.request.write": {
			[]byte(`{"handle":"0123456789abcdef0123456789abcdef","relPath":"requests/get.json","request":{"id":"get","name":"Get","method":"GET","url":"https://example.com","headers":[],"query":[],"variables":[],"body":{"kind":"none","text":"","fileRef":""},"auth":{"kind":"none","user":"","token":"","password":""}}}`),
		},
		"files.close": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"files.download": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt"}`),
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt","save":"browser"}`),
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt","save":"native"}`),
		},
		"files.downloadCancel": {
			[]byte(`{"transferId":"0123456789abcdef0123456789abcdef"}`),
		},
		"files.list": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp","offset":0,"limit":20}`),
		},
		"files.open": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		"files.read": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt","maxBytes":0}`),
		},
		"files.stat": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt"}`),
		},
		"files.reveal": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt"}`),
		},
		"files.upload": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","destDir":"/tmp","name":"file.txt","size":0}`),
		},
		"files.uploadCancel": {
			[]byte(`{"transferId":"0123456789abcdef0123456789abcdef"}`),
		},
		// Both values, because the flag is the whole method: a probe set that
		// only ever says "true" would accept a schema that had made the field
		// a constant.
		"files.visible": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","visible":true}`),
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","visible":false}`),
		},
		"files.watch": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","paths":[]}`),
		},
		"git.close": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"git.commit": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","message":"update","amend":false}`),
		},
		"git.diff": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"file.txt","side":"unstaged","maxBytes":1024}`),
		},
		"git.headMessage": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"git.log": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"git.open": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","cwd":"/tmp"}`),
		},
		"git.remote": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"git.stage": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","paths":[]}`),
		},
		"git.stageAll": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"git.status": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"git.unstage": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","paths":[]}`),
		},
		"git.unstageAll": {
			[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef"}`),
		},
		"secrets.captureDismiss": {
			[]byte(`{"captureId":"cap_0123456789abcdef0123456789abcdef"}`),
		},
		"secrets.captureSave": {
			[]byte(`{"captureId":"cap_0123456789abcdef0123456789abcdef"}`),
		},
		"secrets.detect": {
			[]byte(`{"line":"echo hello","revision":1}`),
		},
		"secrets.paneClosed": {
			[]byte(`{"paneId":"pane-1"}`),
		},
		"secrets.saveKeyMaterial": {
			[]byte(`{"keyText":"private-key"}`),
		},
		"secrets.saveKeyPassphrase": {
			[]byte(`{"keyRow":"secrow:0123456789abcdef0123456789abcdef","passphrase":""}`),
		},
		"secrets.savePassword": {
			[]byte(`{"password":"password"}`),
		},
		"secrets.usage": {
			[]byte(`{"row":"secrow:0123456789abcdef0123456789abcdef"}`),
		},
		"vault.activity": {
			[]byte(`{}`),
		},
		"vault.changePassphrase": {
			[]byte(`{"oldPassphrase":"old","newPassphrase":"new"}`),
		},
		"vault.createSecret": {
			[]byte(`{"name":"token","kind":"api-token","value":""}`),
		},
		"vault.deleteSecret": {
			[]byte(`{"id":"secrow:0123456789abcdef0123456789abcdef"}`),
		},
		"vault.inventory": {
			[]byte(`{}`),
		},
		"vault.regenerateRecovery": {
			[]byte(`{"passphrase":"passphrase"}`),
		},
		"vault.renameSecret": {
			[]byte(`{"id":"secrow:0123456789abcdef0123456789abcdef","name":"renamed"}`),
		},
		"vault.replaceSecret": {
			[]byte(`{"id":"secrow:0123456789abcdef0123456789abcdef","value":""}`),
		},
		"vault.reset": {
			[]byte(`{}`),
		},
		"vault.resetPreview": {
			[]byte(`{}`),
		},
		"vault.resolveLine": {
			[]byte(`{"line":"echo hello"}`),
		},
		"vault.seal": {
			[]byte(`{}`),
		},
		"vault.setAutoSeal": {
			[]byte(`{"minutes":0}`),
		},
		"vault.setDefaultProvider": {
			[]byte(`{"provider":"file"}`),
		},
		"vault.setup": {
			[]byte(`{"passphrase":"hunter2"}`),
		},
		"vault.status": {
			[]byte(`{}`),
		},
		"vault.unlockResolved": {
			[]byte(`{"requestId":"request-1","outcome":"cancelled"}`),
		},
		"vault.unseal": {
			[]byte(`{"means":"passphrase","secret":"hunter2"}`),
		},
		"open": {
			[]byte(`{"cols":80,"rows":24}`),
			// No port: local, a saved connection, and a direct host. Absence is
			// the ordinary claim and must stay accepted on every branch.
			[]byte(`{"cols":80,"rows":24,"kind":"local"}`),
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","profileId":"srv-01"}`),
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01"}`),
			// The port a Quick Connect line chose rides the open (nocx-u0yy1),
			// and the contract's `integer` is the mathematical value: `22.0`
			// and `2.2e1` are 22 on both sides.
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":1}`),
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":22}`),
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":65535}`),
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":2222}`),
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":22.0}`),
			[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":2.2e1}`),
		},
		"resize": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","cols":80,"rows":24}`),
		},
		"close": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		"attach": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","offset":0}`),
		},
		"ack": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","offset":0}`),
		},
		"sshConfig.aliases": {
			[]byte(`{}`),
			[]byte(`null`),
		},
		"sshConfig.path": {
			[]byte(`{}`),
			[]byte(`null`),
		},
		"layout.read": {
			[]byte(`{}`),
			[]byte(`null`),
		},
		"workspaces.create": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c001","name":"Workspace","firstTab":{"id":"0198f2b0-0000-7000-8000-00000000c002","layout":"row"},"firstPane":{"id":"0198f2b0-0000-7000-8000-00000000c003","kind":"local","sizeShare":1}}`),
		},
		"workspaces.rename": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c001","name":"Workspace"}`),
		},
		"workspaces.recolour": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c001","colour":null}`),
		},
		"workspaces.reorder": {
			[]byte(`{"ids":["0198f2b0-0000-7000-8000-00000000c001"]}`),
		},
		"workspaces.close": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c001"}`),
		},
		"tabs.create": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004","workspaceId":"workspace:default","layout":"column","firstPane":{"id":"0198f2b0-0000-7000-8000-00000000c005","kind":"local","sizeShare":1}}`),
		},
		"tabs.rename": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004","name":null}`),
		},
		"tabs.recolour": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004","colour":null}`),
		},
		"tabs.pin": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004"}`),
		},
		"tabs.setPanel": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004","view":"ports","collapsed":false}`),
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004","view":"","collapsed":true}`),
		},
		"tabs.reorder": {
			[]byte(`{"workspaceId":"workspace:default","ids":["0198f2b0-0000-7000-8000-00000000c004"]}`),
		},
		"tabs.close": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004"}`),
		},
		"panes.create": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c006","tabId":"0198f2b0-0000-7000-8000-00000000c004","kind":"local","sizeShare":1}`),
		},
		"panes.move": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c006","tabId":"0198f2b0-0000-7000-8000-00000000c004"}`),
		},
		"panes.setCwd": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c006","cwd":"/tmp"}`),
		},
		// A press names the pane and the observation that offered the button
		// (nocx-oalo1.5.4). Both are required: a press with no epoch is about
		// a state nobody named, and the epoch is minted from 1.
		"pane.reconnect": {
			[]byte(`{"paneId":"pane-1","connectionEpoch":1,"action":"soft"}`),
			[]byte(`{"paneId":"pane-1","connectionEpoch":1}`),
			[]byte(`{"paneId":"pane-1","connectionEpoch":9007199254740993}`),
		},
		// The far helper's refresh press names the same two facts: the pane
		// whose observation offered it and that observation's epoch
		// (ADR-727g63tr decision 2).
		"connection.helperRefresh": {
			[]byte(`{"paneId":"pane-1","connectionEpoch":1}`),
			[]byte(`{"paneId":"pane-1","connectionEpoch":9007199254740993}`),
		},
		"panes.close": {
			[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c006"}`),
		},
		"sessions.live": {
			[]byte(`{}`),
			[]byte(`null`),
			[]byte(`{"retryHelperUpdatePaneId":"my-pane"}`),
			[]byte(`{"acknowledgeHelperUpdateSessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		"sessions.inventory": {
			[]byte(`{}`),
			[]byte(`null`),
		},

		// One probe per outcome, because the outcome is what decides which
		// other field may appear at all (nocx-uo1k6).
		"host.resolved": {
			[]byte(`{"outcome":"ok","path":"/tmp/chosen"}`),
			[]byte(`{"outcome":"cancelled"}`),
			[]byte(`{"outcome":"failed","error":"the dialog could not be presented"}`),
			[]byte(`{"outcome":"unavailable"}`),
		},
		"host.attentionActivated": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		"detach": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		// The emitting view asks twice over: once before a person has picked
		// a pane, and once for the pane they picked (nocx-02uci).
		"agent.emitting": {
			[]byte(`{}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		// The calibration asks the same way, and answers with an action —
		// never with a label, which is what the bead is falsified by
		// (nocx-etejh).
		"agent.calibration": {
			[]byte(`{}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef"}`),
		},
		"agent.calibration.answer": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","action":"begin"}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","action":"abandon"}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","action":"capture","step":0}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","action":"skip","step":3}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","action":"redo","step":1}`),
		},
		// Settings reads and writes the existing single agentrecord.Store; each
		// registered method has a schema-valid probe so the registry-wide
		// contract check detects drift in this UI surface as well.
		"agentRecords.list": {
			[]byte(`{}`),
		},
		// Detection takes one optional flag: absent means the cached pass,
		// true asks the login shell again.
		"agentRecords.detect": {
			[]byte(`{}`),
			[]byte(`{"refresh":false}`),
			[]byte(`{"refresh":true}`),
		},
		"agentRecords.catalogue": {
			[]byte(`{}`),
			[]byte(`{"refresh":false}`),
			[]byte(`{"refresh":true}`),
		},
		"agentRecords.save": {
			[]byte(`{"id":"custom-agent","displayName":"Custom agent","command":"/usr/bin/env","args":["--flag"],"icon":"sparkles","colour":"#ffffff","disabled":false,"env":["MODE=dev"],"resume":{"sessionIdArgs":[],"resumeIdArgs":[],"resumeCwdArgs":[]}}`),
		},
		"agentRecords.remove": {
			[]byte(`{"id":"custom-agent"}`),
		},
		// Listing asks nothing: a backend composes exactly one scope, so
		// there is no workspace to select. `{}` is what the client sends and
		// the only shape worth probing for a noParams() method.
		"agentAccess.list": {
			[]byte(`{}`),
		},
		// Forgetting names the one answer by the three facts the person was
		// shown. The durable scope key is deliberately not among them — it is
		// composed in internal/app, and a second speller of it here is how the
		// two halves of one rule drift (nocx-6jbad).
		"agentAccess.forget": {
			// The machine is part of the address (nocx-50w7p.16): two
			// machines' answers for one executable are two rows, so a
			// payload without one names no row.
			[]byte(`{"executable":"/run/current-system/sw/bin/claude","digest":"55640c4f3b8769e625c91e6aeaac3032c713a8bd0b83e04c9265772d7cb40825","workspace":"default","machine":{"kind":"local"}}`),
		},
		// Typing carries a pane and text and NEVER an agent or a state, both
		// of which the backend reads for itself (nocx-dkawo.1). The submit
		// key is asked for explicitly; absent is false, which is the safe
		// direction.
		"agent.type": {
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","text":"wake up"}`),
			[]byte(`{"sessionId":"0123456789abcdef0123456789abcdef","text":"wake up","submit":true}`),
		},
		// A person's own rule for an agent (nocx-y6w66). The read takes
		// nothing: the whole set is a handful of agents, and a page that asked
		// for one row would have to keep the others in step with an edit made
		// from somewhere else. The document is TEXT and not an object, because
		// what a person edits is the rule itself.
		"agent.rules": {
			[]byte(`{}`),
		},
		// A message into the turn that is already running: the run it belongs
		// to and the words, and nothing else — the message reaches an agent
		// that already holds the conversation.
		"agent.steer": {
			[]byte(`{"runId":7,"text":"also check the second log"}`),
		},
		"agent.rules.set": {
			[]byte(`{"agent":"claude","document":"{\"agent\":\"claude\",\"anchors\":[],\"branches\":[],\"default\":\"unknown\"}"}`),
		},
		"agent.rules.setEnabled": {
			[]byte(`{"agent":"claude","enabled":false}`),
			[]byte(`{"agent":"claude","enabled":true}`),
		},
		"session.sudoPasswordResolved": {
			[]byte(`{"requestId":"aaaaaaaaaaaaaaaaaaaaaaaaaa","outcome":"cancel"}`),
			[]byte(`{"requestId":"aaaaaaaaaaaaaaaaaaaaaaaaaa","outcome":"submit","password":"fixture"}`),
		},
		"agent.rules.delete": {
			[]byte(`{"agent":"claude"}`),
		},
		// The panel's component install names nothing about the machine: one
		// verified component per profile, whichever tab asked first, so a
		// session, a module or a path here would be a second way to choose what
		// runs (ALX-3250). It names only the attempt, because two tabs of one
		// window share a socket and the progress frames have to be told apart
		// (ALX-3512).
		"serverpanel.install": {
			[]byte(`{"installId":"018f4c1a-2b3c-7def-8a01-23456789abcd"}`),
			[]byte(`{"installId":"018f4c1a-2b3c-7def-8a01-23456789abce"}`),
		},
	}
	for method := range registered {
		if _, ok := valid[method]; !ok {
			t.Errorf("registered method %s has no valid params probes", method)
		}
	}
	for method := range valid {
		if _, ok := registered[method]; !ok {
			t.Errorf("valid params probes have no registered method %s", method)
		}
	}

	for method, spec := range registered {
		name := method + ".params.schema.json"
		if _, ok := contracts[method]; !ok {
			t.Errorf("registered method %s has no params contract", method)
			continue
		}
		schema := loadSchema(t, name)
		probes := append([]paramsProbe{}, invalid...)
		// A field the contract REFUSES, or one it REQUIRES, must be judged the
		// same way by the decoder: a schema that promised a shape no build
		// accepts (or one that accepted a shape the schema forbids) is the
		// defect these probes exist to catch (codex P2 rounds 2 and 3).
		for _, raw := range map[string][][]byte{
			"files.download": {
				[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt","save":"other"}`),
				[]byte(`{"bindingId":"0123456789abcdef0123456789abcdef","path":"/tmp/file.txt","save":null}`),
			},
			// uistate.set carries the panel's WIDTH and nothing else
			// (ADR-x7cvh8e1): the old window-wide pair is refused.
			"agent.newChat": {
				[]byte(`{"model":"provider/model"}`),
				[]byte(`{"sessionId":" ","model":null}`),
				[]byte(`{"sessionId":"session-1","model":42}`),
				[]byte(`{"sessionId":"session-1","agentId":"pi"}`),
			},
			"uistate.set": {
				[]byte(`{"sidebar":{"width":240,"collapsed":false},"activeTab":"","rail":{"items":[]}}`),
				[]byte(`{"sidebar":{"width":240,"activeViewId":"ports"},"activeTab":"","rail":{"items":[]}}`),
				// A missing rail is not "no items": it would erase an
				// arrangement, so both the schema and the decoder refuse it.
				[]byte(`{"sidebar":{"width":240},"activeTab":""}`),
				// Nor is a rail that is null, empty, or whose item list is null.
				// Each of the three leaves the Go slice nil, and the store reads a
				// nil list the same way it reads an empty one — every element
				// hidden — which is the same loss by a shorter path.
				[]byte(`{"sidebar":{"width":240},"activeTab":"","rail":null}`),
				[]byte(`{"sidebar":{"width":240},"activeTab":"","rail":{}}`),
				[]byte(`{"sidebar":{"width":240},"activeTab":"","rail":{"items":null}}`),
				// The same distinction one level up: the schema says object and
				// string, and a null member is neither.
				[]byte(`{"sidebar":null,"activeTab":"","rail":{"items":[]}}`),
				[]byte(`{"sidebar":{"width":240},"activeTab":null,"rail":{"items":[]}}`),
				// An item without an id names nothing.
				[]byte(`{"sidebar":{"width":240},"activeTab":"","rail":{"items":[{"visible":true}]}}`),
				// `visible` is REQUIRED and a boolean: absent or null is not
				// "hidden". A plain bool used to decode both as false and store
				// an arrangement the request never asked for.
				[]byte(`{"sidebar":{"width":240},"activeTab":"","rail":{"items":[{"id":"files"}]}}`),
				[]byte(`{"sidebar":{"width":240},"activeTab":"","rail":{"items":[{"id":"files","visible":null}]}}`),
			},
			// tabs.setPanel's two values are REQUIRED, not defaulted: a missing
			// `view` decodes as "" and would erase the tab's remembered panel,
			// and a missing `collapsed` would expand a collapsed one.
			"tabs.setPanel": {
				[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004","collapsed":true}`),
				[]byte(`{"id":"0198f2b0-0000-7000-8000-00000000c004","view":"ports"}`),
			},
			// A panel's scheme is `dark` or `light` and nothing else: a theme
			// id is the renderer's own catalogue, and the frame has no third
			// colour to paint it in. Null, an empty string and a number are the
			// shapes a lenient decoder would read as "no scheme".
			"serverpanel.bootstrap": {
				[]byte(`{"sessionId":"s-1","module":"services","theme":"solarized-light"}`),
				[]byte(`{"sessionId":"s-1","module":"services","theme":""}`),
				[]byte(`{"sessionId":"s-1","module":"services","theme":null}`),
				[]byte(`{"sessionId":"s-1","module":"services","theme":1}`),
			},
			"sessions.live": {
				[]byte(`{"retryHelperUpdatePaneId":"my-pane","acknowledgeHelperUpdateSessionId":"0123456789abcdef0123456789abcdef"}`),
			},
			// THE PORT MATRIX, both halves (nocx-u0yy1). A value the schema
			// and the decoder must judge the same way: null, out of range, a
			// fraction, a string, and the port on a branch that has no
			// destination of its own — including the raw KEY, so an empty
			// profileId is refused with the port and not read as "no profile".
			"open": {
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":null}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":0}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":65536}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":22.5}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"srv-01","port":"22"}`),
				[]byte(`{"cols":80,"rows":24,"kind":"local","port":22}`),
				[]byte(`{"cols":80,"rows":24,"host":"srv-01","port":22}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","port":22}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","host":"","port":22}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","profileId":"srv-01","port":22}`),
				[]byte(`{"cols":80,"rows":24,"kind":"ssh","profileId":"","host":"srv-01","port":22}`),
			},
		}[method] {
			probes = append(probes, newParamsProbe(raw))
		}
		switch method {
		case "ports.status", "ports.sample", "ports.pause", "ports.visible":
			probes = append(probes, newParamsProbe([]byte(`{"profileId":"profile-1"}`)))
		case "secrets.detect", "vault.resolveLine":
			// These methods intentionally accept an empty object and use a
			// tolerant decoder for optional input; malformed JSON values
			// remain the shared shape rejection for them.
			probes = []paramsProbe{
				newParamsProbe([]byte(`[]`)),
				newParamsProbe([]byte(`"scalar"`)),
				newParamsProbe([]byte(`true`)),
			}
		case "rpc.cancel":
			// JSON-RPC permits string and number ids, so the shared id-length
			// and numeric probes are valid for this method.
			probes = []paramsProbe{
				newParamsProbe([]byte(`[]`)),
				newParamsProbe([]byte(`"scalar"`)),
				newParamsProbe([]byte(`true`)),
				newParamsProbe([]byte(`{"unknown":true}`)),
				newParamsProbe([]byte(`{"id":null}`)),
				newParamsProbe([]byte(`{"id":{}}`)),
			}
		}
		for _, probe := range probes {
			probe := probe
			t.Run(method+"/"+probe.label, func(t *testing.T) {
				schemaErr := validateJSONErr(schema, probe.raw)
				validatorMsg := spec.validate(probe.raw)
				if schemaErr == nil {
					t.Fatalf("method %s: schema accepted invalid probe %s; validator says %q", method, probe.label, validatorMsg)
				}
				if validatorMsg == "" {
					t.Fatalf("method %s: registered validator accepted invalid probe %s rejected by schema: %v", method, probe.label, schemaErr)
				}
			})
		}
		for _, raw := range valid[method] {
			raw := raw
			label := newParamsProbe(raw).label
			t.Run(method+"/accept/"+label, func(t *testing.T) {
				if err := validateJSONErr(schema, raw); err != nil {
					t.Fatalf("method %s: schema rejected valid probe %s: %v", method, label, err)
				}
				if msg := spec.validate(raw); msg != "" {
					t.Fatalf("method %s: registered validator rejected schema-accepted valid probe %s: %s", method, label, msg)
				}
			})
		}
	}

	for method := range registered {
		if _, ok := contracts[method]; !ok {
			continue
		}
		path := filepath.Join(contractDir, method+".params.schema.json")
		raw, readErr := os.ReadFile(path) //nolint:gosec // path is registration-derived under contracts/
		if readErr != nil {
			t.Fatalf("read %s: %v", path, readErr)
		}
		var metadata struct {
			AdditionalProperties *bool    `json:"additionalProperties"`
			Required             []string `json:"required"`
		}
		if parseErr := json.Unmarshal(raw, &metadata); parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		if metadata.AdditionalProperties == nil || *metadata.AdditionalProperties {
			t.Errorf("%s must set additionalProperties to false", path)
		}
		if metadata.Required == nil {
			t.Errorf("%s must declare required, including when it is empty", path)
		}
	}
}

func TestDecodeObjectRejectsUnknownTrailingAndNamedNull(t *testing.T) {
	type params struct {
		Required string `json:"required"`
	}
	tests := []struct {
		name string
		raw  json.RawMessage
		want string
	}{
		{name: "malformed object", raw: json.RawMessage(`{`), want: "params must be a JSON object"},
		{name: "top-level null", raw: json.RawMessage(`null`)},
		{name: "empty object", raw: json.RawMessage(`{}`)},
		{name: "named value", raw: json.RawMessage(`{"required":"ok"}`)},
		{name: "named null", raw: json.RawMessage(`{"required":null}`), want: "required must not be null"},
		{name: "unknown field", raw: json.RawMessage(`{"unknown":true}`), want: `unknown field "unknown"`},
		{name: "trailing value", raw: json.RawMessage(`{} {}`), want: "trailing content after the params object"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var got params
			if msg := decodeObject(test.raw, &got, "required"); msg != test.want {
				t.Fatalf("decodeObject(%s) = %q, want %q", test.raw, msg, test.want)
			}
		})
	}
}

func TestProfileDomainParamsSchemasMatchRuntimeBounds(t *testing.T) {
	logger := log.NewSlogAdapter(nil)
	server := NewWSServer(logger, newRegWithStub(logger))
	idAtLimit := strings.Repeat("x", profile.MaxIDRunes)
	nameAtLimit := strings.Repeat("n", maxConfigNameRunes)
	if len(idAtLimit) != profile.MaxIDRunes || len(nameAtLimit) != maxConfigNameRunes {
		t.Fatal("boundary fixtures have the wrong length")
	}
	overID := idAtLimit + "x"
	overName := nameAtLimit + "n"
	const paneIDLimit = 128
	paneIDAtLimit := strings.Repeat("p", paneIDLimit)
	overPaneID := paneIDAtLimit + "p"

	profileParams := func(id, name, group string) map[string]any {
		return map[string]any{
			"id": id, "type": "ssh", "name": name, "group": group,
			"options": map[string]any{"host": "example.com"},
		}
	}
	groupParams := func(id, name, parent string) map[string]any {
		return map[string]any{"id": id, "name": name, "parentGroupId": parent}
	}
	cases := []struct {
		method string
		valid  any
		over   any
	}{
		{"profiles.create/id", profileParams(idAtLimit, nameAtLimit, idAtLimit), profileParams(overID, nameAtLimit, idAtLimit)},
		{"profiles.create/name", profileParams(idAtLimit, nameAtLimit, idAtLimit), profileParams(idAtLimit, overName, idAtLimit)},
		{"profiles.create/group", profileParams(idAtLimit, nameAtLimit, idAtLimit), profileParams(idAtLimit, nameAtLimit, overID)},
		{"profiles.update/id", profileParams(idAtLimit, nameAtLimit, idAtLimit), profileParams(overID, nameAtLimit, idAtLimit)},
		{"profiles.update/name", profileParams(idAtLimit, nameAtLimit, idAtLimit), profileParams(idAtLimit, overName, idAtLimit)},
		{"profiles.update/group", profileParams(idAtLimit, nameAtLimit, idAtLimit), profileParams(idAtLimit, nameAtLimit, overID)},
		{"groups.create/id", groupParams(idAtLimit, nameAtLimit, idAtLimit), groupParams(overID, nameAtLimit, idAtLimit)},
		{"groups.create/name", groupParams(idAtLimit, nameAtLimit, idAtLimit), groupParams(idAtLimit, overName, idAtLimit)},
		{"groups.create/parent", groupParams(idAtLimit, nameAtLimit, idAtLimit), groupParams(idAtLimit, nameAtLimit, overID)},
		{"groups.update/id", groupParams(idAtLimit, nameAtLimit, idAtLimit), groupParams(overID, nameAtLimit, idAtLimit)},
		{"groups.update/name", groupParams(idAtLimit, nameAtLimit, idAtLimit), groupParams(idAtLimit, overName, idAtLimit)},
		{"groups.update/parent", groupParams(idAtLimit, nameAtLimit, idAtLimit), groupParams(idAtLimit, nameAtLimit, overID)},
		{"groups.apply/id", []any{groupParams(idAtLimit, nameAtLimit, idAtLimit)}, []any{groupParams(overID, nameAtLimit, idAtLimit)}},
		{"groups.apply/name", []any{groupParams(idAtLimit, nameAtLimit, idAtLimit)}, []any{groupParams(idAtLimit, overName, idAtLimit)}},
		{"groups.apply/parent", []any{groupParams(idAtLimit, nameAtLimit, idAtLimit)}, []any{groupParams(idAtLimit, nameAtLimit, overID)}},
		{"groups.impact/id", map[string]any{"group": groupParams(idAtLimit, nameAtLimit, idAtLimit)}, map[string]any{"group": groupParams(overID, nameAtLimit, idAtLimit)}},
		{"groups.impact/name", map[string]any{"group": groupParams(idAtLimit, nameAtLimit, idAtLimit)}, map[string]any{"group": groupParams(idAtLimit, overName, idAtLimit)}},
		{"groups.impact/parent", map[string]any{"group": groupParams(idAtLimit, nameAtLimit, idAtLimit)}, map[string]any{"group": groupParams(idAtLimit, nameAtLimit, overID)}},
		{"groups.impact/delete", map[string]any{"deleteGroupId": idAtLimit}, map[string]any{"deleteGroupId": overID}},
		{"profiles.moveImpact/profileId", map[string]any{"profileIds": []string{idAtLimit}, "targetGroupId": idAtLimit}, map[string]any{"profileIds": []string{overID}, "targetGroupId": idAtLimit}},
		{"profiles.moveImpact/targetGroupId", map[string]any{"profileIds": []string{idAtLimit}, "targetGroupId": idAtLimit}, map[string]any{"profileIds": []string{idAtLimit}, "targetGroupId": overID}},
		{"ports.status/paneId", map[string]any{"paneId": paneIDAtLimit}, map[string]any{"paneId": overPaneID}},
		{"ports.sample/paneId", map[string]any{"paneId": paneIDAtLimit}, map[string]any{"paneId": overPaneID}},
		{"ports.pause/paneId", map[string]any{"paneId": paneIDAtLimit, "paused": true}, map[string]any{"paneId": overPaneID, "paused": true}},
		{"ports.visible/paneId", map[string]any{"paneId": paneIDAtLimit, "visible": true}, map[string]any{"paneId": overPaneID, "visible": true}},
		// The seam methods that take a profile id. They validate through
		// validateProfileID, so they are bounded by the same domain ceiling
		// the mint guarantees — and their contracts said 256 and 512 until
		// nocx-ms4xq, which is a length a renderer built to the contract
		// would have been answered -32602 for.
		{"connections.test/profileId", map[string]any{"profileId": idAtLimit}, map[string]any{"profileId": overID}},
		{"tunnel.open/profileId", map[string]any{"profileId": idAtLimit, "destination": "example.com:22"}, map[string]any{"profileId": overID, "destination": "example.com:22"}},
		{"shell.footprint.uninstall/profileId", map[string]any{"profileId": idAtLimit}, map[string]any{"profileId": overID}},
		{"shell.footprint.helperUninstall/profileId", map[string]any{"profileId": idAtLimit, "fingerprint": "SHA256:abc", "path": "~/.nocx/helper/1/"}, map[string]any{"profileId": overID, "fingerprint": "SHA256:abc", "path": "~/.nocx/helper/1/"}},
	}
	for _, test := range cases {
		test := test
		method := test.method
		if slash := strings.IndexByte(method, '/'); slash >= 0 {
			method = method[:slash]
		}
		t.Run(test.method, func(t *testing.T) {
			spec, ok := server.methods[method]
			if !ok {
				t.Fatalf("method is not registered")
			}
			schema := loadSchema(t, method+".params.schema.json")
			for label, value := range map[string]struct {
				payload any
				reject  bool
			}{
				"at-limit":   {payload: test.valid},
				"over-limit": {payload: test.over, reject: true},
			} {
				raw, err := json.Marshal(value.payload)
				if err != nil {
					t.Fatalf("%s marshal: %v", label, err)
				}
				schemaErr := validateJSONErr(schema, raw)
				runtimeErr := spec.validate(raw)
				if value.reject {
					if schemaErr == nil || runtimeErr == "" {
						t.Fatalf("%s accepted over-limit value: schema=%v runtime=%q", label, schemaErr, runtimeErr)
					}
					continue
				}
				if schemaErr != nil || runtimeErr != "" {
					t.Fatalf("%s rejected boundary value: schema=%v runtime=%q", label, schemaErr, runtimeErr)
				}
			}
		})
	}
}
