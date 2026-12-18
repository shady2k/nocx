package session

import (
	"testing"
	"time"
)

func TestConnectedExpiryDuringAdmissionWithSilentClient(t *testing.T) {
	var fire func()
	drained := make(chan struct{})
	l := newDaemonLifecycleWithTimer(time.Hour, ConnectedIdleGrace, func() { close(drained) }, func(_ time.Duration, f func()) lifecycleTimer { fire = f; return inertLifecycleTimer{} })
	defer l.stop()
	l.clientBound()
	ssh, err := l.admitSSH()
	if err != nil {
		t.Fatal(err)
	}
	admission, err := l.admit()
	if err != nil {
		t.Fatal(err)
	}
	ssh()
	fire()
	select {
	case <-drained:
		t.Fatal("drained during admission")
	default:
	}
	admission()
	select {
	case <-drained:
	default:
		t.Fatal("expired connected deadline lost after failed admission")
	}
}
