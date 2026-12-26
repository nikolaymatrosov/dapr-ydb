package ydbstate

import (
	"errors"
	"testing"

	"github.com/dapr/components-contrib/state"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// marshalValue is pure and needs no database: []byte is stored verbatim, everything
// else is JSON-encoded (matches the Dapr conformance assertDataEquals expectations).
// YDB-backed behavior lives in integration_test.go (build tag `integration`).
func TestMarshalValue(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   any
		want string
	}{
		{"raw bytes verbatim", []byte("hello\x00\x01"), "hello\x00\x01"},
		{"string is json-encoded", "hello world", `"hello world"`},
		{"empty string is json-encoded", "", `""`},
		{"int is json-encoded", 123, "123"},
		{"bool is json-encoded", true, "true"},
		{"struct is json-encoded", struct {
			A int `json:"a"`
		}{A: 5}, `{"a":5}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := marshalValue(tc.in)
			if err != nil {
				t.Fatalf("marshalValue(%v) error: %v", tc.in, err)
			}
			if string(got) != tc.want {
				t.Errorf("marshalValue(%v) = %q; want %q", tc.in, got, tc.want)
			}
		})
	}
}

// daprd only maps a pluggable store's failure to HTTP 409 when the gRPC status is
// FailedPrecondition with exactly one BadRequest violation on the "etag" field.
// status.Convert is what the gRPC server applies to the error the store returns.
func TestETagMismatchGRPCStatus(t *testing.T) {
	t.Parallel()
	mismatch := classifyTxError(state.NewETagError(state.ETagMismatch, nil), "conditional write")

	var etagErr *state.ETagError
	if !errors.As(mismatch, &etagErr) || etagErr.Kind() != state.ETagMismatch {
		t.Fatalf("error = %v; want *state.ETagError of kind mismatch", mismatch)
	}

	cases := map[string]error{
		"single operation": mismatch,
		"bulk operation":   errors.Join(state.NewBulkStoreError("k", mismatch)),
	}
	for name, err := range cases {
		st := status.Convert(err)
		if st.Code() != codes.FailedPrecondition {
			t.Errorf("%s: code = %v; want FailedPrecondition", name, st.Code())
		}
		details := st.Details()
		if len(details) != 1 {
			t.Errorf("%s: details = %v; want exactly one", name, details)
			continue
		}
		br, ok := details[0].(*errdetails.BadRequest)
		if !ok || len(br.GetFieldViolations()) != 1 || br.GetFieldViolations()[0].GetField() != "etag" {
			t.Errorf("%s: detail = %v; want one BadRequest violation on etag", name, details[0])
		}
	}

	if st := status.Convert(classifyTxError(errors.New("boom"), "conditional write")); st.Code() != codes.Unknown {
		t.Errorf("other error: code = %v; want Unknown", st.Code())
	}
}
