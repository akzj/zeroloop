package store

import (
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/store/storetest"
)

func openContractStore(t *testing.T, publisher event.Publisher) func() storetest.ContractStore {
	path := filepath.Join(t.TempDir(), "store.json")
	return func() storetest.ContractStore {
		j, err := OpenJSONWithEvents(path, publisher)
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
}

func TestAgentEventsResumeDurablePages(t *testing.T) {
	storetest.CheckChat(t, openContractStore)
}
