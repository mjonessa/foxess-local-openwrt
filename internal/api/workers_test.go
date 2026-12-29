package api

import (
	"testing"
	"testing/synctest"
	"time"
)

// TestWaitCommandsOutlastsTheClient: a command whose client went away is
// still running; WaitCommands returns only once it has ended (its audit
// row is its last store write, and the store closes next).
func TestWaitCommandsOutlastsTheClient(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := &Server{}
		ended := false
		s.workers.Go(func() { time.Sleep(commandTimeout); ended = true })
		s.WaitCommands()
		if !ended {
			t.Fatal("WaitCommands returned while a command was running")
		}
	})
}
