// Package grpcstore carries the sessionstore.Store contract over gRPC on a
// Unix socket: Client implements Store against a driver sidecar, and NewServer
// wraps any Store as the kaddie.sessionstore.v1.Store service.
package grpcstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/stats"

	"github.com/morozj01/kaddie/pkg/sessionstore"
	"github.com/morozj01/kaddie/pkg/sessionstore/storepb"
)

const (
	// MaxMessageBytes bounds a single gRPC message in both directions. It
	// admits a whole session-sized Append and a line of any permitted size.
	MaxMessageBytes = 128 << 20
	// readChunkBytes is the payload at which a Read stream sends a message.
	readChunkBytes = 1 << 20
)

// NewServer returns a gRPC server exposing store as kaddie.sessionstore.v1.Store.
func NewServer(store sessionstore.Store, opts ...grpc.ServerOption) *grpc.Server {
	opts = append([]grpc.ServerOption{
		grpc.MaxRecvMsgSize(MaxMessageBytes),
		grpc.MaxSendMsgSize(MaxMessageBytes),
	}, opts...)
	srv := grpc.NewServer(opts...)
	storepb.RegisterStoreServer(srv, &service{store: store})
	return srv
}

// Drain is how long Serve keeps serving once shutdown is requested. A driver
// sidecar gets SIGTERM together with kaddie-sessions, which still writes
// through it while it hands over (Session Store §3.6), so the driver serves
// until its client has gone: until no connection has been open for Idle, but
// never longer than Deadline. The zero Drain stops at once.
type Drain struct {
	Idle, Deadline time.Duration
}

// Serve serves store on a Unix socket at socketPath until ctx is done or
// SIGTERM/SIGINT arrives, then drains and stops gracefully. A socket file
// left by a dead process is removed first.
func Serve(ctx context.Context, socketPath string, store sessionstore.Store, drain Drain) error {
	if err := os.Remove(socketPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	lis, err := net.Listen("unix", socketPath)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", socketPath, err)
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGTERM, os.Interrupt)
	defer stop()
	conns := newConnCounter()
	srv := NewServer(store, grpc.StatsHandler(conns))
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		conns.waitGone(drain)
		srv.GracefulStop()
	}()
	err = srv.Serve(lis)
	stop()
	<-done
	if err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return err
	}
	return nil
}

// connCounter is a stats.Handler that counts open client connections.
type connCounter struct {
	mu      sync.Mutex
	open    int
	changed chan struct{}
}

func newConnCounter() *connCounter { return &connCounter{changed: make(chan struct{})} }

func (c *connCounter) TagConn(ctx context.Context, _ *stats.ConnTagInfo) context.Context { return ctx }
func (c *connCounter) TagRPC(ctx context.Context, _ *stats.RPCTagInfo) context.Context   { return ctx }
func (c *connCounter) HandleRPC(context.Context, stats.RPCStats)                         {}

func (c *connCounter) HandleConn(_ context.Context, s stats.ConnStats) {
	delta := 0
	switch s.(type) {
	case *stats.ConnBegin:
		delta = 1
	case *stats.ConnEnd:
		delta = -1
	default:
		return
	}
	c.mu.Lock()
	c.open += delta
	close(c.changed)
	c.changed = make(chan struct{})
	c.mu.Unlock()
}

func (c *connCounter) waitGone(d Drain) {
	deadline := time.NewTimer(d.Deadline)
	defer deadline.Stop()
	for {
		c.mu.Lock()
		open, changed := c.open, c.changed
		c.mu.Unlock()
		if open > 0 {
			select {
			case <-deadline.C:
				return
			case <-changed:
			}
			continue
		}
		quiet := time.NewTimer(d.Idle)
		select {
		case <-deadline.C:
			quiet.Stop()
			return
		case <-quiet.C:
			return
		case <-changed:
			quiet.Stop()
		}
	}
}

type service struct {
	storepb.UnimplementedStoreServer
	store sessionstore.Store
}

func (s *service) Append(ctx context.Context, req *storepb.AppendRequest) (*storepb.AppendResponse, error) {
	err := s.store.Append(ctx, sessionstore.SessionID(req.GetSessionId()), req.GetExpectedSeq(), req.GetLines())
	if err != nil {
		return nil, toStatus(err)
	}
	return &storepb.AppendResponse{}, nil
}

func (s *service) Read(req *storepb.ReadRequest, stream grpc.ServerStreamingServer[storepb.ReadResponse]) error {
	it, err := s.store.Read(stream.Context(), sessionstore.SessionID(req.GetSessionId()), req.GetFromSeq())
	if err != nil {
		return toStatus(err)
	}
	defer it.Close()
	var chunk [][]byte
	size := 0
	flush := func() error {
		if len(chunk) == 0 {
			return nil
		}
		err := stream.Send(&storepb.ReadResponse{Lines: chunk})
		chunk, size = nil, 0
		return err
	}
	for it.Next() {
		line := bytes.Clone(it.Line())
		chunk = append(chunk, line)
		size += len(line)
		if size >= readChunkBytes {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	if err := it.Err(); err != nil {
		return toStatus(err)
	}
	return flush()
}

func (s *service) PutSummary(ctx context.Context, req *storepb.PutSummaryRequest) (*storepb.PutSummaryResponse, error) {
	if err := s.store.PutSummary(ctx, sessionstore.SessionID(req.GetSessionId()), req.GetSummary()); err != nil {
		return nil, toStatus(err)
	}
	return &storepb.PutSummaryResponse{}, nil
}

func (s *service) GetSummary(ctx context.Context, req *storepb.GetSummaryRequest) (*storepb.GetSummaryResponse, error) {
	sum, err := s.store.GetSummary(ctx, sessionstore.SessionID(req.GetSessionId()))
	if err != nil {
		return nil, toStatus(err)
	}
	return &storepb.GetSummaryResponse{Summary: sum}, nil
}

func (s *service) ListSummaries(ctx context.Context, req *storepb.ListSummariesRequest) (*storepb.ListSummariesResponse, error) {
	page, err := s.store.ListSummaries(ctx, sessionstore.PageRequest{Token: req.GetToken(), Limit: int(req.GetLimit())})
	if err != nil {
		return nil, toStatus(err)
	}
	items := make([]*storepb.SummaryItem, len(page.Items))
	for i, it := range page.Items {
		items[i] = &storepb.SummaryItem{SessionId: string(it.ID), Summary: it.Summary}
	}
	return &storepb.ListSummariesResponse{Items: items, NextToken: page.NextToken}, nil
}

func (s *service) Delete(ctx context.Context, req *storepb.DeleteRequest) (*storepb.DeleteResponse, error) {
	if err := s.store.Delete(ctx, sessionstore.SessionID(req.GetSessionId())); err != nil {
		return nil, toStatus(err)
	}
	return &storepb.DeleteResponse{}, nil
}

func (s *service) Capabilities(context.Context, *storepb.CapabilitiesRequest) (*storepb.CapabilitiesResponse, error) {
	c := s.store.Capabilities()
	return &storepb.CapabilitiesResponse{
		MaxLineBytes:    c.MaxLineBytes,
		MaxSessionBytes: c.MaxSessionBytes,
		Search:          c.Search,
		NativeRetention: c.NativeRetention,
		Immutable:       c.Immutable,
		Export:          c.Export,
	}, nil
}
