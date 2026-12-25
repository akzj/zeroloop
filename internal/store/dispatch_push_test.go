package store

import (
	"testing"

	"github.com/akzj/zeroloop/internal/store/storetest"
)

func TestPrepareDispatchChecksCurrentPolicyAndDoesNotReissue(t *testing.T) {
	storetest.CheckDispatch(t, openContractStore)
}
