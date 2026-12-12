package readable_test

import (
	"errors"
	"net/http"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/readable"
)

func TestKubeError(t *testing.T) {
	gr := schema.GroupResource{Resource: "pods"}
	status := func(code int32, reason metav1.StatusReason) error {
		return &apierrors.StatusError{ErrStatus: metav1.Status{Status: metav1.StatusFailure, Code: code, Reason: reason, Message: "msg " + string(reason)}}
	}
	for _, tc := range []struct {
		name          string
		err           error
		want          string
		wantForbidden bool
	}{
		{"403 is Forbidden and told to the caller", apierrors.NewForbidden(gr, "x", errors.New("no")), api.ReasonForbidden, true},
		{"404", apierrors.NewNotFound(gr, "x"), api.ReasonNotFound, false},
		{"400", apierrors.NewBadRequest("bad"), api.ReasonInvalidArguments, false},
		{"422", status(http.StatusUnprocessableEntity, metav1.StatusReasonInvalid), api.ReasonInvalidArguments, false},
		{"504", apierrors.NewTimeoutError("slow", 1), api.ReasonTimeout, false},
		{"503 is the source being down", apierrors.NewServiceUnavailable("metrics"), api.ReasonSourceUnavailable, false},
		{"429", apierrors.NewTooManyRequests("slow down", 3), api.ReasonRateLimited, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			told := false
			err := readable.KubeError(tc.err, "pods", func() { told = true })
			var ae *api.Error
			if !errors.As(err, &ae) || ae.Reason != tc.want {
				t.Fatalf("err = %v, want reason %s", err, tc.want)
			}
			if told != tc.wantForbidden {
				t.Errorf("onForbidden called = %v, want %v", told, tc.wantForbidden)
			}
		})
	}

	t.Run("a nil callback is allowed", func(t *testing.T) {
		if err := readable.KubeError(apierrors.NewForbidden(gr, "x", errors.New("no")), "pods", nil); err == nil {
			t.Fatal("no error")
		}
	})
	t.Run("429 keeps the retry delay", func(t *testing.T) {
		err := readable.KubeError(apierrors.NewTooManyRequests("slow down", 3), "pods", nil)
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Details["retryAfterSeconds"] != 3 {
			t.Errorf("details = %+v", ae)
		}
	})
	t.Run("an error that isn't a status comes back unchanged", func(t *testing.T) {
		plain := errors.New("dial tcp: refused")
		if err := readable.KubeError(plain, "pods", nil); !errors.Is(err, plain) {
			t.Errorf("err = %v", err)
		}
	})
}
