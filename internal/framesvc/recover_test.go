package framesvc

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/nicois/prox/pkg/hooks"

	"foxesslocal/internal/store"
)

func TestOnDataPanicRepanicsInTests(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "s.db"), "dev")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	svc := &Service{
		st:    st,
		clock: time.Now,
		flows: map[string]*flow{"c1": {c2s: newReasm(), s2c: newReasm()}},
	}
	svc.capture = func(string, bool, []byte) { panic("boom") }
	defer func() {
		if recover() == nil {
			t.Fatal("OnData panic was swallowed in tests")
		}
	}()
	svc.OnData(&hooks.Conn{ID: "c1"}, hooks.DirC2S, []byte{1, 2, 3})
	t.Fatal("unreachable")
}

func TestSafeTickPanicsRepaincInTests(t *testing.T) {
	p := &poller{
		target: func(time.Time) (string, bool) { return "c1", true },
		clock:  time.Now,
		read:   func(_ context.Context, _, _, _ int) ([]uint16, error) { panic("read boom") },
	}
	_ = p
	defer func() {
		if recover() == nil {
			t.Fatal("safeTick panic was swallowed in tests")
		}
	}()
	p.safeTick(context.Background())
	t.Fatal("unreachable")
}
