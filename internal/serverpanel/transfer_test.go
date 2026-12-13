package serverpanel

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shady2k/nocx/internal/transfer"
)

type transferTestBridge struct {
	done   chan struct{}
	source transfer.Source
}

func (*transferTestBridge) HostKind() string                               { return "local" }
func (b *transferTestBridge) Done() <-chan struct{}                        { return b.done }
func (*transferTestBridge) Exec(context.Context, ExecRequest) BridgeAnswer { return BridgeAnswer{} }
func (b *transferTestBridge) Downloader() transfer.Source                  { return b.source }

type transferTestFS struct{}

func (transferTestFS) Open(name string) (transfer.RemoteReader, int64, error) {
	file, err := os.Open(name)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, err
	}
	return file, info.Size(), nil
}

func TestPanelDownloadReservationChecksFrameAndLifetime(t *testing.T) {
	now := time.Now()
	l := &Launcher{now: func() time.Time { return now }, live: make(map[string]*frame)}
	s := &Source{launcher: l}
	host := &transferTestBridge{done: make(chan struct{}), source: transfer.NewSource(transferTestFS{}, transfer.DefaultChunk)}
	session := make(chan struct{})
	f := &frame{
		owner: 1, session: "session", module: "files", url: "frame",
		ctx: t.Context(), sessionDone: session, bridge: host,
	}
	l.live["frame-id"] = f
	t.Cleanup(func() { l.dropPreparedDownload(f, 0) })
	name := filepath.Join(t.TempDir(), "document.bin")
	if err := os.WriteFile(name, []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}
	request := streamOpen{
		Op: "stream.open", Kind: "file.download", ID: 1,
		Args: []byte(`{"path":` + strconv.Quote(name) + `}`),
	}
	f.module = "logs"
	if reply := l.openDownload(t.Context(), f, request); reply.Error != FailureUnsupported {
		t.Fatalf("logs module downloaded a file: %+v", reply)
	}
	f.module = "files"
	if reply := l.openDownload(t.Context(), f, request); reply.Error != "" {
		t.Fatalf("prepare: %+v", reply)
	}
	ticket := f.download.ticket
	for _, wrong := range []struct {
		owner        uint64
		session, url string
		done         <-chan struct{}
	}{
		{2, f.session, f.url, session},
		{1, "other-session", f.url, session},
		{1, f.session, "other-frame", session},
		{1, f.session, f.url, make(chan struct{})},
	} {
		if _, ok := s.ReserveDownload(wrong.owner, wrong.session, wrong.url, ticket, wrong.done); ok {
			t.Fatalf("mismatched frame reserved a download: %+v", wrong)
		}
	}
	if got, ok := s.ReserveDownload(1, f.session, f.url, ticket, session); !ok || got != "document.bin" {
		t.Fatalf("reserve = %q, %t", got, ok)
	}
	if _, ok := s.ReserveDownload(1, f.session, f.url, ticket, session); ok {
		t.Fatal("second dialog or replay was accepted")
	}
	stream, ok := s.FinishDownload(1, f.session, f.url, ticket, session, true)
	if !ok {
		t.Fatal("matching reservation was refused")
	}
	var content strings.Builder
	if size, err := stream.Source.Get(t.Context(), stream.File, &content, nil); err != nil || size != 7 || content.String() != "fixture" {
		t.Fatalf("read %d bytes %q, %v", size, content.String(), err)
	}
	_ = stream.File.Close()
	if _, ok := s.FinishDownload(1, f.session, f.url, ticket, session, true); ok {
		t.Fatal("completed ticket was replayed")
	}

	request.ID++
	if reply := l.openDownload(t.Context(), f, request); reply.Error != "" {
		t.Fatalf("prepare: %+v", reply)
	}
	ticket = f.download.ticket
	if _, ok := s.ReserveDownload(1, f.session, f.url, ticket, session); !ok {
		t.Fatal("second file could not start")
	}
	close(host.done)
	if _, ok := s.FinishDownload(1, f.session, f.url, ticket, session, true); ok {
		t.Fatal("download survived a disconnected generation")
	}
}

type recordingUpload struct{ content string }

func (u *recordingUpload) UploadFile(_ context.Context, _ uint32, _ string, _ int64, _ string, body io.Reader) error {
	data, err := io.ReadAll(body)
	u.content = string(data)
	return err
}

func TestPanelUploadRequiresAllChunksAndStopsOnCancel(t *testing.T) {
	u := &uploads{}
	t.Cleanup(func() { u.stop(0) })
	install := &recordingUpload{}
	if fail := u.open(t.Context(), 1, "/file", 2); fail != "" {
		t.Fatal(fail)
	}
	if n, fail := u.write(1, []byte("x")); fail != "" || n != 1 {
		t.Fatalf("write = %d, %v", n, fail)
	}
	if _, fail := u.finish(t.Context(), install, 2, 1); fail == "" || install.content != "" {
		t.Fatal("short upload reached commit")
	}
	if fail := u.open(t.Context(), 3, "/file", 1); fail != "" {
		t.Fatal(fail)
	}
	u.stop(3)
	if _, fail := u.finish(t.Context(), install, 4, 3); fail == "" {
		t.Fatal("cancelled upload reached commit")
	}
	if fail := u.open(t.Context(), 5, "/file", 2); fail != "" {
		t.Fatal(fail)
	}
	if n, fail := u.write(5, []byte("ok")); fail != "" || n != 2 {
		t.Fatalf("write = %d, %v", n, fail)
	}
	if n, fail := u.finish(t.Context(), install, 6, 5); fail != "" || n != 2 || install.content != "ok" {
		t.Fatalf("finish = %d, %v, %q", n, fail, install.content)
	}
}
