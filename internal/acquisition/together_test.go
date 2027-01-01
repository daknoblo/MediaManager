package acquisition

import (
	"testing"

	"github.com/daknoblo/MediaManager/internal/domain"
	"github.com/daknoblo/MediaManager/internal/store"
)

// A search that ends while somebody looks at it is shown either as it was before or as it is
// afterwards, wherever exactly it ends.
func TestASearchEndsWhileSomebodyLooks(t *testing.T) {
	for end := range 6 {
		step := 0
		done := func() bool { step++; return step > end }
		q, hits, err := together(func() (store.Search, error) {
			if done() {
				return store.Search{State: domain.SearchDone, Names: []string{"Glasshouse"}}, nil
			}
			return store.Search{State: domain.SearchRunning}, nil
		}, func() ([]store.Hit, error) {
			if done() {
				return []store.Hit{{ID: 1}}, nil
			}
			return nil, nil
		})
		if err != nil || (len(hits) > 0) == q.State.Open() {
			t.Errorf("after %d steps: %s with %d releases, %v", end, q.State, len(hits), err)
		}
	}
}
