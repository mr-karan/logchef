package datasource

import (
	"testing"

	"github.com/mr-karan/logchef/pkg/models"
)

// The publisher applies committed writes of a source in commit order: a
// write that reaches it after a newer one is skipped, and a newer write
// that does not reinitialize still does when it would skip an older one
// that did.
func TestSourcePublisherAppliesWritesInCommitOrder(t *testing.T) {
	t.Parallel()
	const id = models.SourceID(7)
	type call struct {
		seq    uint64
		action publishAction
		want   string
	}
	run := func(t *testing.T, p *sourcePublisher, calls []call) {
		t.Helper()
		for i, c := range calls {
			got := "skip"
			p.publish(id, c.seq, c.action, func() { got = "apply" }, func() { got = "evict" }, nil)
			if got != c.want {
				t.Errorf("call %d (seq %d): %s, want %s", i, c.seq, got, c.want)
			}
		}
	}

	t.Run("an older update after a newer one", func(t *testing.T) {
		p := newSourcePublisher()
		first, second := p.take(id, true), p.take(id, true)
		run(t, p, []call{{second, reinitEntry, "apply"}, {first, reinitEntry, "skip"}})
	})
	t.Run("an older update after a delete", func(t *testing.T) {
		p := newSourcePublisher()
		update, del := p.take(id, true), p.take(id, false)
		run(t, p, []call{{del, evictEntry, "evict"}, {update, reinitEntry, "skip"}})
	})
	t.Run("a newer plain update supersedes a pending reinitialization", func(t *testing.T) {
		p := newSourcePublisher()
		reinit, plain := p.take(id, true), p.take(id, false)
		run(t, p, []call{{plain, keepEntry, "apply"}, {reinit, reinitEntry, "skip"}})
	})
	t.Run("a rolled-back reinitialization does not hide a committed one", func(t *testing.T) {
		p := newSourcePublisher()
		reinit, plain := p.take(id, true), p.take(id, false)
		rolledBack := p.take(id, true)
		p.cancel(id, rolledBack)
		run(t, p, []call{{plain, keepEntry, "apply"}, {reinit, reinitEntry, "skip"}})
	})
	t.Run("a rolled-back reinitialization adds no rebuild", func(t *testing.T) {
		p := newSourcePublisher()
		rolledBack := p.take(id, true)
		p.cancel(id, rolledBack)
		plain := p.take(id, false)
		run(t, p, []call{{plain, keepEntry, "skip"}})
	})
	t.Run("work after a write is skipped once a newer write was applied", func(t *testing.T) {
		p := newSourcePublisher()
		update, del := p.take(id, false), p.take(id, false)
		p.publish(id, del, evictEntry, func() {}, func() {}, nil)
		ran := false
		p.publish(id, update, keepEntry, func() {}, func() {}, func() { ran = true })
		if ran {
			t.Error("work after an update ran after a newer delete")
		}
	})
	t.Run("a plain update with nothing pending", func(t *testing.T) {
		p := newSourcePublisher()
		reinit := p.take(id, true)
		run(t, p, []call{{reinit, reinitEntry, "apply"}})
		plain := p.take(id, false)
		run(t, p, []call{{plain, keepEntry, "skip"}})
	})
}
