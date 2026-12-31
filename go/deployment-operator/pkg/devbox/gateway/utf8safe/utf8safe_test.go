package utf8safe

import (
	"context"
	"errors"
	"testing"
	"unicode/utf8"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

const bad = "resume failed: \xff\xfe garbage"

func TestStringKeepsValidText(t *testing.T) {
	if got := String("zażółć ✓"); got != "zażółć ✓" {
		t.Fatalf("changed valid text to %q", got)
	}
	if got := String(bad); !utf8.ValidString(got) || got != "resume failed: � garbage" {
		t.Fatalf("got %q", got)
	}
}

func TestMessageFixesNestedRepeatedAndMapStrings(t *testing.T) {
	st := &devboxv1.TunnelStatus{Code: int32(codes.Internal), Message: bad}
	detail, err := anypb.New(&devboxv1.ErrorDetail{Message: "ok"})
	if err != nil {
		t.Fatal(err)
	}
	opaque := &anypb.Any{TypeUrl: "type.googleapis.com/x" + bad, Value: []byte{0xff, 0xfe}}
	st.Details = []*anypb.Any{detail, opaque}
	req := &devboxv1.TunnelConnectRequest{Msg: &devboxv1.TunnelConnectRequest_Error{Error: &devboxv1.TunnelError{Status: st}}}
	if _, err := proto.Marshal(req); err == nil {
		t.Fatal("expected the unfixed message to fail marshaling; the test no longer covers the bug")
	}
	Message(req)
	if _, err := proto.Marshal(req); err != nil {
		t.Fatalf("still fails to marshal: %v", err)
	}
	if opaque.GetTypeUrl() != String("type.googleapis.com/x"+bad) || string(opaque.GetValue()) != "\xff\xfe" {
		t.Fatalf("an Any's type URL is fixed and its value kept: %q %q", opaque.GetTypeUrl(), opaque.GetValue())
	}
	if got := req.GetError().GetStatus().GetMessage(); got != String(bad) {
		t.Fatalf("message %q", got)
	}

	md := &devboxv1.HttpResponseLine{Status: bad, Header: map[string]*devboxv1.MetadataValues{
		"x-ok":  {Value: []string{"fine", bad}},
		"x\xff": {Value: []string{"key was bad"}},
	}}
	Message(md)
	if _, err := proto.Marshal(md); err != nil {
		t.Fatalf("header line still fails to marshal: %v", err)
	}
	if md.GetHeader()["x-ok"].GetValue()[1] != String(bad) {
		t.Fatalf("repeated value not fixed: %v", md.GetHeader()["x-ok"].GetValue())
	}
	if _, ok := md.GetHeader()["x�"]; !ok {
		t.Fatalf("map key not fixed: %v", md.GetHeader())
	}
}

func TestErrorFixesStatusMessage(t *testing.T) {
	err := Error(status.Error(codes.Unavailable, bad))
	st, _ := status.FromError(err)
	if st.Message() != String(bad) {
		t.Fatalf("message %q", st.Message())
	}
	plain := errors.New("not a status")
	if Error(plain) != plain {
		t.Fatal("changed a non-status error")
	}
	if Error(nil) != nil {
		t.Fatal("nil error changed")
	}
	good := status.Error(codes.NotFound, "fine")
	if Error(good) != good {
		t.Fatal("rebuilt an error that needed no fix")
	}
}

func TestUnaryServerInterceptorFixesResponseAndError(t *testing.T) {
	resp, err := UnaryServerInterceptor(context.Background(), nil, &grpc.UnaryServerInfo{}, func(context.Context, any) (any, error) {
		return &devboxv1.CreateInstanceResponse{Message: bad}, status.Error(codes.Internal, bad)
	})
	if got := resp.(*devboxv1.CreateInstanceResponse).GetMessage(); got != String(bad) {
		t.Fatalf("response message %q", got)
	}
	if st, _ := status.FromError(err); st.Message() != String(bad) {
		t.Fatalf("error message %q", st.Message())
	}
}
