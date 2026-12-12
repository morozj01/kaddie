package grpcstore

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	"github.com/kaddieorg/kaddie/pkg/sessionstore"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/storepb"
)

// Client is a sessionstore.Store backed by a driver sidecar.
type Client struct {
	conn *grpc.ClientConn
	rpc  storepb.StoreClient
	caps sessionstore.Capabilities
}

var _ sessionstore.Store = (*Client)(nil)

// Dial connects to the driver listening on the Unix socket at socketPath and
// fetches its capabilities once. It waits for the socket until ctx is done.
// The connection stays open while the client is quiet: the driver drains
// until no connection is open, so an idle channel would let it stop while
// kaddie-sessions still writes through it.
func Dial(ctx context.Context, socketPath string) (*Client, error) {
	return dial(ctx, socketPath)
}

// dial is Dial with base applied before Dial's own options, the way grpc
// applies its defaults.
func dial(ctx context.Context, socketPath string, base ...grpc.DialOption) (*Client, error) {
	conn, err := grpc.NewClient("passthrough:///kaddie-store", append(base,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		}),
		grpc.WithDefaultCallOptions(
			grpc.MaxCallRecvMsgSize(MaxMessageBytes),
			grpc.MaxCallSendMsgSize(MaxMessageBytes),
		),
		grpc.WithIdleTimeout(0),
	)...)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, rpc: storepb.NewStoreClient(conn)}
	resp, err := c.rpc.Capabilities(ctx, &storepb.CapabilitiesRequest{}, grpc.WaitForReady(true))
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("fetch store capabilities: %w", fromStatus(err))
	}
	c.caps = sessionstore.Capabilities{
		MaxLineBytes:    resp.GetMaxLineBytes(),
		MaxSessionBytes: resp.GetMaxSessionBytes(),
		Search:          resp.GetSearch(),
		NativeRetention: resp.GetNativeRetention(),
		Immutable:       resp.GetImmutable(),
		Export:          resp.GetExport(),
	}
	return c, nil
}

func (c *Client) Close() error { return c.conn.Close() }

func (c *Client) Capabilities() sessionstore.Capabilities { return c.caps }

func (c *Client) Append(ctx context.Context, id sessionstore.SessionID, expectedSeq uint64, lines [][]byte) error {
	_, err := c.rpc.Append(ctx, &storepb.AppendRequest{SessionId: string(id), ExpectedSeq: expectedSeq, Lines: lines})
	return fromStatus(err)
}

func (c *Client) Read(ctx context.Context, id sessionstore.SessionID, fromSeq uint64) (sessionstore.LineIterator, error) {
	ctx, cancel := context.WithCancel(ctx)
	stream, err := c.rpc.Read(ctx, &storepb.ReadRequest{SessionId: string(id), FromSeq: fromSeq})
	if err != nil {
		cancel()
		return nil, fromStatus(err)
	}
	return &lineIterator{stream: stream, cancel: cancel}, nil
}

func (c *Client) PutSummary(ctx context.Context, id sessionstore.SessionID, summary []byte) error {
	_, err := c.rpc.PutSummary(ctx, &storepb.PutSummaryRequest{SessionId: string(id), Summary: summary})
	return fromStatus(err)
}

func (c *Client) GetSummary(ctx context.Context, id sessionstore.SessionID) ([]byte, error) {
	resp, err := c.rpc.GetSummary(ctx, &storepb.GetSummaryRequest{SessionId: string(id)})
	if err != nil {
		return nil, fromStatus(err)
	}
	return resp.GetSummary(), nil
}

func (c *Client) ListSummaries(ctx context.Context, page sessionstore.PageRequest) (sessionstore.SummaryPage, error) {
	resp, err := c.rpc.ListSummaries(ctx, &storepb.ListSummariesRequest{Token: page.Token, Limit: int32(page.Limit)})
	if err != nil {
		return sessionstore.SummaryPage{}, fromStatus(err)
	}
	items := make([]sessionstore.SummaryItem, len(resp.GetItems()))
	for i, it := range resp.GetItems() {
		items[i] = sessionstore.SummaryItem{ID: sessionstore.SessionID(it.GetSessionId()), Summary: it.GetSummary()}
	}
	return sessionstore.SummaryPage{Items: items, NextToken: resp.GetNextToken()}, nil
}

func (c *Client) Delete(ctx context.Context, id sessionstore.SessionID) error {
	_, err := c.rpc.Delete(ctx, &storepb.DeleteRequest{SessionId: string(id)})
	return fromStatus(err)
}

type lineIterator struct {
	stream grpc.ServerStreamingClient[storepb.ReadResponse]
	cancel context.CancelFunc
	lines  [][]byte
	cur    []byte
	err    error
	done   bool
}

func (it *lineIterator) Next() bool {
	for len(it.lines) == 0 {
		if it.done {
			return false
		}
		resp, err := it.stream.Recv()
		if err != nil {
			it.done = true
			it.cur = nil
			if !errors.Is(err, io.EOF) {
				it.err = fromStatus(err)
			}
			return false
		}
		it.lines = resp.GetLines()
	}
	it.cur, it.lines = it.lines[0], it.lines[1:]
	return true
}

func (it *lineIterator) Line() []byte { return it.cur }
func (it *lineIterator) Err() error   { return it.err }

func (it *lineIterator) Close() error {
	it.cancel()
	return nil
}
