package edgeauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
)

const NodeRoutesPath = "/internal/v1/node-routes"

type nodeRoutesResponse struct {
	Nodes []centeridentity.NodeRoute `json:"nodes"`
}

func NodeRoutesHandler(source centeridentity.NodeRouteSource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		nodes, err := source.NodeRoutes(r.Context())
		respond(w, nodeRoutesResponse{Nodes: nodes}, err)
	})
}

func (c *InternalClient) NodeRoutes(ctx context.Context) ([]centeridentity.NodeRoute, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://enrollment"+NodeRoutesPath, nil)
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
	var response nodeRoutesResponse
	dec := json.NewDecoder(res.Body)
	if err := dec.Decode(&response); err != nil {
		return nil, err
	}
	if response.Nodes == nil || dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("invalid node routes snapshot")
	}
	return response.Nodes, nil
}
