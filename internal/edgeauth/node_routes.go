package edgeauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"

	"github.com/akzj/zeroloop/internal/centeridentity"
)

const NodeRoutesPath = "/internal/v1/node-routes"

func NodeRoutesHandler(source centeridentity.NodeRouteSource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var after uint64
		if cursor := r.URL.Query().Get("after"); cursor != "" {
			var err error
			after, err = strconv.ParseUint(cursor, 10, 64)
			if err != nil {
				http.Error(w, "invalid node route cursor", http.StatusBadRequest)
				return
			}
		}
		changes, err := source.NodeRouteChanges(r.Context(), after)
		respond(w, changes, err)
	})
}

func (c *InternalClient) NodeRouteChanges(ctx context.Context, after uint64) ([]centeridentity.RouteChange, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Origin+NodeRoutesPath+"?after="+strconv.FormatUint(after, 10), nil)
	if err != nil {
		return nil, err
	}
	res, err := c.HTTP.Do(r)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("node routes: HTTP %d", res.StatusCode)
	}
	var changes []centeridentity.RouteChange
	dec := json.NewDecoder(http.MaxBytesReader(nil, res.Body, 128<<10))
	if err := dec.Decode(&changes); err != nil {
		return nil, err
	}
	if changes == nil || len(changes) > centeridentity.RouteChangePageSize || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid node route page")
	}
	for _, change := range changes {
		if change.Sequence <= after {
			return nil, errors.New("unordered node route page")
		}
		after = change.Sequence
	}
	return changes, nil
}
