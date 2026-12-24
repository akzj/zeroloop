package storeprotocol

import "context"

// ReadyExecutors discovers candidates only. PrepareDispatch authorizes each offer.
type ReadyExecutors interface {
	ListReadyExecutors(context.Context, ReadyExecutorsRequest) (ReadyExecutorsPage, error)
}

type ReadyExecutorsRequest struct {
	CenterID string `json:"center_id"`
	After    string `json:"after,omitempty"`
}
type ReadyExecutorsPage struct {
	IDs  []string `json:"ids"`
	Next string   `json:"next,omitempty"`
}
