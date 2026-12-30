package centerexecutor

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centertask"
	executor "github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/transport"
)

// No HTTP, WebSocket, implicit retries or job identifiers in this channel.
type memoryChannel struct {
	in, out chan []byte
	closed  <-chan struct{}
	stop    context.CancelFunc
}

func memoryPair(ctx context.Context) (transport.Channel, transport.Channel) {
	ctx, stop := context.WithCancel(ctx)
	a, b := make(chan []byte), make(chan []byte)
	return memoryChannel{a, b, ctx.Done(), stop}, memoryChannel{b, a, ctx.Done(), stop}
}

func (c memoryChannel) Send(ctx context.Context, data []byte) error {
	select {
	case <-c.closed:
		return io.ErrClosedPipe
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.closed:
		return io.ErrClosedPipe
	case c.out <- bytes.Clone(data):
		return nil
	}
}

func (c memoryChannel) Receive(ctx context.Context) ([]byte, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.closed:
		return nil, io.EOF
	case b := <-c.in:
		return b, nil
	}
}

func (c memoryChannel) Close() error { c.stop(); return nil }

func TestExecutorChannelRecoveryWithoutWebSocket(t *testing.T) {
	t.Run("disconnect", func(t *testing.T) { testChannelRecovery(t, false) })
	t.Run("explicit cancel then disconnect", func(t *testing.T) { testChannelRecovery(t, true) })
}

func testChannelRecovery(t *testing.T, requestCancel bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	s, err := store.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	const node = "node-a"
	if _, err := s.RegisterExecutor(ctx, "operator", node, node); err != nil {
		t.Fatal(err)
	}
	_, leaf := testClientCert(t, node, 1)
	identity, err := centeridentity.New(fixtureRegistry{s: s, pins: map[string][32]byte{node: centeridentity.PublicKeyHash(leaf)}}, centeridentity.Executor, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	principal, err := identity.Verify(ctx, tls.ConnectionState{PeerCertificates: []*x509.Certificate{leaf}, VerifiedChains: [][]*x509.Certificate{{leaf}}})
	if err != nil {
		t.Fatal(err)
	}
	hint := make(chan struct{}, 1)
	handler := Handler{Identity: identity, Scheduler: centerschedule.Scheduler{CenterID: "center", Store: s}, ReconcileInterval: time.Second, SubscribeCancel: func(string) (<-chan struct{}, func()) { return hint, func() {} }}
	other, end := memoryPair(ctx)
	if err := handler.ServeChannel(ctx, centeridentity.Principal{}, other, true); !errors.Is(err, centeridentity.ErrDenied) {
		t.Fatal(err)
	}
	if _, err := end.Receive(ctx); !errors.Is(err, io.EOF) {
		t.Fatal("rejected channel left open", err)
	}
	auth := storetest.Grant(t, s, node)
	q := storetest.Submission(storeprotocol.JobSpec{ID: "job", ExecutorID: node, ContentRef: "content", Authorization: auth})
	q.Envelope, err = centertask.MarshalEnvelope(centertask.NewEnvelope(centertask.Payload{
		JobID: "job", WorkerID: "worker", TargetID: node, Purpose: "content", Permission: "content", Version: centertask.VersionShellV1, ExpiresAt: time.Now().Add(time.Minute),
	}, []byte("fixture")))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SubmitSealedJob(ctx, q); err != nil {
		t.Fatal(err)
	}
	var pending executor.Offer
	result := centerprotocol.Result{LogsRef: "logs"}
	if requestCancel {
		result.ExitCode = 130
		result.Cancelled = true
	}
	runs, recovered := 0, 0
	server, client := memoryPair(ctx)
	exec := &executor.Client{
		Verify: func(centertask.Payload, []byte) error { return nil },
		Execute: func(ctx context.Context, offer executor.Offer, _ centertask.Payload) (centerprotocol.Result, error) {
			runs++
			if requestCancel {
				scope := storeprotocol.JobScope{User: auth.User, WorkspaceID: auth.WorkspaceID, AgentID: auth.AgentID, ExecutorID: node}
				if _, err := s.CancelAgentJob(ctx, scope, offer.JobID); err != nil {
					return centerprotocol.Result{}, err
				}
				hint <- struct{}{}
				select {
				case <-offer.Cancelled:
				case <-ctx.Done():
					return centerprotocol.Result{}, ctx.Err()
				}
			}
			pending = offer
			// Disconnect before writing the final result. Keep the local outbox.
			_ = client.Close()
			return result, nil
		},
		Recover: func(ctx context.Context, send func(executor.Offer, centerprotocol.Result) error) error {
			if pending.JobID == "" {
				return nil
			}
			if err := send(pending, result); err != nil {
				return err
			}
			recovered++
			return nil
		},
	}
	serve := func(ch transport.Channel) <-chan error {
		done := make(chan error, 1)
		go func() { done <- handler.ServeChannel(ctx, principal, ch, true) }()
		return done
	}
	done := serve(server)
	exec.Dial = func(_ context.Context, wantDrain bool) (transport.Channel, bool, error) {
		return client, wantDrain, nil
	}
	if err := exec.Run(ctx); err == nil {
		t.Fatal("missing disconnect")
	}
	<-done
	if !requestCancel {
		select {
		case <-pending.Cancelled:
			t.Fatal("disconnect delivered a cancellation")
		default:
		}
	}
	job, err := s.Job(ctx, "job")
	if err != nil || job.State != storeprotocol.ResultUnknown || job.DispatchID != pending.DispatchID {
		t.Fatalf("after disconnect: %+v %v", job, err)
	}
	server, client = memoryPair(ctx)
	done = serve(server)
	changed := make(chan struct{})
	close(changed)
	if err := exec.RunWithDrain(ctx, changed); err != nil {
		t.Fatal(err)
	}
	<-done
	job, err = s.Job(ctx, "job")
	if err != nil || job.State != storeprotocol.Finished || job.Result != result || runs != 1 || recovered != 1 || ctx.Err() != nil {
		t.Fatalf("after recovery: %+v %v runs=%d recovered=%d", job, err, runs, recovered)
	}
}
