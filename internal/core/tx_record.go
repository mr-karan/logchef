package core

import "github.com/mr-karan/logchef/internal/store"

// thenRecord returns fn followed, once fn succeeds, by record in the same
// transaction. A write uses it to hand its results, which fn assigned, to a
// caller's recorder before the commit. record runs after every branch of fn
// that returns nil, so the caller sees no-ops too.
func thenRecord(fn, record func(tx store.StoreOps) error) func(tx store.StoreOps) error {
	return func(tx store.StoreOps) error {
		if err := fn(tx); err != nil {
			return err
		}
		return record(tx)
	}
}
