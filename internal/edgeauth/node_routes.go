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

func NodeRoutesHandler(source centeridentity.NodeRouteSource) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		snapshot, err := source.NodeRoutes(r.Context())
		respond(w, snapshot, err)
	})
}

func (c *InternalClient) NodeRoutes(ctx context.Context) (centeridentity.RouteSnapshot, error) {
	r, err := http.NewRequestWithContext(ctx, http.MethodGet, c.Origin+NodeRoutesPath, nil)
	if err != nil {
		return centeridentity.RouteSnapshot{}, err
	}
	res, err := c.HTTP.Do(r)
	if err != nil {
		return centeridentity.RouteSnapshot{}, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return centeridentity.RouteSnapshot{}, fmt.Errorf("node routes: HTTP %d", res.StatusCode)
	}
	var response centeridentity.RouteSnapshot
	dec := json.NewDecoder(res.Body)
	if err := dec.Decode(&response); err != nil {
		return centeridentity.RouteSnapshot{}, err
	}
	if response.Nodes == nil || dec.Decode(new(any)) != io.EOF {
		return centeridentity.RouteSnapshot{}, errors.New("invalid node routes snapshot")
	}
	return response, nil
}
