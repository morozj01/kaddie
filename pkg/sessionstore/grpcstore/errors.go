package grpcstore

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

const errorDomain = "kaddie.sessionstore.v1"

var sentinels = []struct {
	err    error
	code   codes.Code
	reason string
}{
	{sessionstore.ErrConflict, codes.Aborted, "CONFLICT"},
	{sessionstore.ErrLineTooLarge, codes.InvalidArgument, "LINE_TOO_LARGE"},
	{sessionstore.ErrSessionTooLarge, codes.ResourceExhausted, "SESSION_TOO_LARGE"},
	{sessionstore.ErrNotFound, codes.NotFound, "NOT_FOUND"},
	{sessionstore.ErrImmutable, codes.FailedPrecondition, "IMMUTABLE"},
	{sessionstore.ErrCorrupt, codes.DataLoss, "CORRUPT"},
}

func toStatus(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	for _, s := range sentinels {
		if errors.Is(err, s.err) {
			st := status.New(s.code, err.Error())
			if withInfo, derr := st.WithDetails(&errdetails.ErrorInfo{Reason: s.reason, Domain: errorDomain}); derr == nil {
				st = withInfo
			}
			return st.Err()
		}
	}
	switch {
	case errors.Is(err, context.Canceled):
		return status.Error(codes.Canceled, err.Error())
	case errors.Is(err, context.DeadlineExceeded):
		return status.Error(codes.DeadlineExceeded, err.Error())
	}
	return status.Error(codes.Unknown, err.Error())
}

type wireError struct {
	sentinel error
	msg      string
}

func (e *wireError) Error() string { return e.msg }
func (e *wireError) Unwrap() error { return e.sentinel }

func fromStatus(err error) error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return err
	}
	for _, d := range st.Details() {
		info, ok := d.(*errdetails.ErrorInfo)
		if !ok || info.GetDomain() != errorDomain {
			continue
		}
		for _, s := range sentinels {
			if s.reason == info.GetReason() {
				return &wireError{sentinel: s.err, msg: st.Message()}
			}
		}
	}
	switch st.Code() {
	case codes.Canceled:
		return &wireError{sentinel: context.Canceled, msg: st.Message()}
	case codes.DeadlineExceeded:
		return &wireError{sentinel: context.DeadlineExceeded, msg: st.Message()}
	}
	return err
}
