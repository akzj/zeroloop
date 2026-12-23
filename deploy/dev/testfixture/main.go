// testfixture inspects edge bindings and job output in Compose tests.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/storeclient"
)

func main() {
	if len(os.Args) != 3 {
		log.Fatal("expected action and job id")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := run(ctx, os.Args[1], os.Args[2]); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, operation, id string) error {
	if operation == "binding" {
		root, err := edgeauth.LoadPublic("/stack/binding-public.pem")
		if err != nil {
			return err
		}
		service := edgeauth.NewInternalClient("/runtime/enrollment-gateway/service.sock")
		defer service.HTTP.CloseIdleConnections()
		dir := edgeauth.Directory{HTTP: service.HTTP, Origin: "http://enrollment", Root: root}
		key, err := dir.Key(ctx, id, edgeauth.ExecutorInput)
		if err != nil {
			return err
		}
		_, err = fmt.Println(centersecret.KeyID(key.Bytes()))
		return err
	}
	store := storeclient.NewClient("/runtime/store/store.sock")
	defer store.CloseIdleConnections()
	job := keyservice.Job{ID: id, Workspace: "dev-workspace", Agent: "dev-agent", Executor: "dev-executor"}
	if operation == "recover-record" {
		j, err := store.Job(ctx, id)
		if err != nil {
			return err
		}
		env, err := store.GetSealed(ctx, j.Result.LogsRef)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(struct {
			Offer    centerexecutor.Offer
			Code     int
			Envelope centersecret.Envelope
		}{centerexecutor.Offer{JobID: id, DispatchID: j.DispatchID, ContentRef: j.Spec.ContentRef}, j.Result.ExitCode, env})
	}

	var secrets map[string]string
	raw, err := os.ReadFile("/stack/secrets.json")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(raw, &secrets); err != nil {
		return err
	}
	worker, err := keyservice.NewClient("/runtime/keys/service.sock", secrets["KEY_SERVICE_WORKER"])
	if err != nil {
		return err
	}
	defer worker.Close()
	switch operation {
	case "snapshot":
		env, err := store.GetSealed(ctx, id+"-output")
		if err != nil {
			return err
		}
		plain, err := worker.OpenSnapshot(ctx, job, env)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(plain)
		return err
	default:
		return errors.New("unknown test fixture action")
	}
}
