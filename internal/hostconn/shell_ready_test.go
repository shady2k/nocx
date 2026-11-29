package hostconn_test

import (
	"testing"
	"testing/synctest"

	"github.com/shady2k/nocx/internal/hostconn"
	"github.com/shady2k/nocx/internal/hostconn/hostconntest"
)

func TestShellReadinessFollowsConfirmationAndCloseOnTheSameLease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mgr, sup := managerOn(t, &memoryCarrier{}, hostconntest.New())
		var facts factLog
		stop := sup.Watch(facts.add)
		defer stop()
		warm := acquire(t, mgr, hostconn.HoldsNone)
		defer warm.Release()
		shell := acquire(t, mgr, hostconn.HoldsPlainShell)
		defer shell.Release()
		synctest.Wait()
		opening := sup.Facts()
		if opening.ShellReady || opening.PlainShells != 1 {
			t.Fatalf("pending shell facts = %+v, want protected but not ready", opening)
		}
		shell.SetShellReady(true)
		synctest.Wait()
		ready := sup.Facts()
		if !ready.ShellReady || ready.Generation != opening.Generation || ready.Seq <= opening.Seq {
			t.Fatalf("confirmed shell facts = %+v after %+v, want a new observation on the same link", ready, opening)
		}
		if _, ok := facts.find(func(f hostconn.Facts) bool { return f.Seq == ready.Seq && f.ShellReady }); !ok {
			t.Fatal("watch did not receive shell confirmation")
		}
		shell.SetShellReady(false)
		shell.Release()
		shell.SetShellReady(true) // a retired lease must not make the warm link ready again
		synctest.Wait()
		closed := sup.Facts()
		if closed.ShellReady || closed.Generation != ready.Generation || closed.Seq <= ready.Seq {
			t.Fatalf("closed shell facts = %+v after %+v, want a new observation on the same warm link", closed, ready)
		}
		if _, ok := facts.find(func(f hostconn.Facts) bool { return f.Seq == closed.Seq && !f.ShellReady }); !ok {
			t.Fatal("watch did not receive shell close")
		}
	})
}
