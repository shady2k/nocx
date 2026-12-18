package session

import (
	"testing"
	"time"
)

func TestSSHAdmissionAfterLastSession(t *testing.T) {
	l := newDaemonLifecycle(time.Hour, time.Hour, nil)
	defer l.stop()
	l.clientBound()
	l.sessionStarted()
	release, err := l.admitSSH()
	if err != nil {
		t.Fatal(err)
	}
	l.fireDrained(l.markSessionEnded())
	if l.requestStop() {
		t.Fatal("stopped while SSH resource is active")
	}
	next, err := l.admitSSH()
	if err != nil {
		t.Fatalf("opening another SSH resource: %v", err)
	}
	next()
	release()
	if !l.requestStop() {
		t.Fatal("did not drain after SSH release")
	}
}

func TestSSHAdmissionRearmsConnectedDeadline(t *testing.T) {
	var fire func()
	l := newDaemonLifecycleWithTimer(time.Hour, ConnectedIdleGrace, nil, func(_ time.Duration, f func()) lifecycleTimer {
		fire = f
		return inertLifecycleTimer{}
	})
	defer l.stop()
	l.clientBound()
	release, err := l.admitSSH()
	if err != nil {
		t.Fatal(err)
	}
	old := fire
	old()
	release()
	if fire == nil {
		t.Fatal("no connected deadline")
	}
	fire()
	if !l.draining {
		t.Fatal("silent client retained daemon after SSH ended")
	}
}
