package grpcstore

import (
	"context"

	"google.golang.org/grpc"
)

func DialOver(ctx context.Context, socketPath string, defaults ...grpc.DialOption) (*Client, error) {
	return dial(ctx, socketPath, defaults...)
}
