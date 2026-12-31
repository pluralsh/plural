package scm

import (
	"context"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pb "github.com/pluralsh/plural/go/deployment-operator/internal/proto/scm"
)

func RegisterGRPCServer(registrar grpc.ServiceRegistrar, clientProvider func() Client) {
	pb.RegisterScmServiceServer(registrar, &scmGRPCServer{
		clientProvider: clientProvider,
	})
}

type scmGRPCServer struct {
	pb.UnimplementedScmServiceServer

	clientProvider func() Client
}

func (in *scmGRPCServer) GetPRDetails(ctx context.Context, req *pb.GetPRDetailsRequest) (*pb.GetPRDetailsResponse, error) {
	if req == nil || req.GetPrUrl() == "" {
		return nil, status.Error(codes.InvalidArgument, "pr_url is required")
	}

	if in.clientProvider == nil {
		return nil, status.Error(codes.FailedPrecondition, "SCM client is not configured")
	}

	details, err := in.clientProvider().GetPRDetails(ctx, req.GetPrUrl())
	if err != nil {
		return nil, status.Errorf(codes.Internal, "failed to fetch PR details from SCM: %v", err)
	}

	return &pb.GetPRDetailsResponse{Details: in.toGrpcPrDetails(details)}, nil
}

func (in *scmGRPCServer) toGrpcPrDetails(pr *PRDetails) *pb.PRDetails {
	if pr == nil {
		return nil
	}

	out := &pb.PRDetails{
		Title:   pr.Title,
		Body:    pr.Body,
		HeadRef: pr.HeadRef,
		State:   string(pr.State),
	}

	for _, c := range pr.Comments {
		out.Comments = append(out.Comments, &pb.PRComment{
			Id:            c.ID,
			Type:          string(c.Type),
			Author:        c.Author,
			Body:          c.Body,
			CreatedAtUnix: c.CreatedAt.Unix(),
			FilePath:      c.FilePath,
			StartLine:     int32(c.StartLine),
			Line:          int32(c.Line),
		})
	}

	for _, check := range pr.CIChecks {
		out.CiChecks = append(out.CiChecks, &pb.CICheck{
			Name:       check.Name,
			Status:     check.Status,
			Conclusion: check.Conclusion,
			CheckRunId: check.CheckRunID,
		})
	}

	return out
}
