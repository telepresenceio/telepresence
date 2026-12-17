package namespaces

import (
	"strconv"
	"sync"
	"testing"

	"github.com/google/uuid"
)

// A cluster test can't force the interleaving of set with addSubscriber and
// removeSubscriber, so this test runs them concurrently and relies on -race
// (and the runtime's map and channel checks) to catch an unsynchronized
// iteration, or a send on a closed channel.
func TestSubscribersAreSafeDuringSet(t *testing.T) {
	h := &namesspacesHandle{interestedParties: make(map[uuid.UUID]chan<- struct{})}
	const iterations = 2000
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range iterations {
			h.set([]string{"ns-" + strconv.Itoa(i)})
		}
	}()
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range iterations {
				id, ch := h.addSubscriber()
				<-ch // the initial notification
				h.removeSubscriber(id)
			}
		}()
	}
	wg.Wait()
}
