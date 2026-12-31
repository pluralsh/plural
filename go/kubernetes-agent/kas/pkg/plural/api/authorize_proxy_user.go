package api

import (
	"context"
	"fmt"

	console "github.com/pluralsh/plural/go/client"
	"github.com/pluralsh/plural/go/kubernetes-agent/pkg/plural"
	"github.com/pluralsh/plural/go/polly/algorithms"
)

func AuthorizeProxyUser(ctx context.Context, token, clusterId, pluralURL string, insecureSkipTLSVerify bool) (*AuthorizeProxyUserResponse, error) {
	client := plural.NewUnauthorized(pluralURL, insecureSkipTLSVerify)
	resp, err := client.Console.TokenExchange(ctx, fmt.Sprintf("plrl:%s:%s", clusterId, token))
	if err != nil {
		return nil, err
	}

	return &AuthorizeProxyUserResponse{
		AccessAs: &AccessAsProxyAuthorization{
			AccessAs: &AccessAsProxyAuthorization_User{
				User: &AccessAsUserAuthorization{
					// console never hands out a jit group through the exchange, but should it, it isn't bound by the cluster check
					// the local path makes, so it is never trusted from here
					Groups: WithoutJITGroups(algorithms.Map(resp.TokenExchange.Groups, func(g *console.TokenExchange_TokenExchange_Groups) string {
						return g.Name
					})),
					Roles: algorithms.Map(resp.TokenExchange.BoundRoles, func(r *console.TokenExchange_TokenExchange_BoundRoles) string {
						return r.Name
					}),
				},
			},
		},
		User: &User{
			Id:       resp.TokenExchange.ID,
			Username: resp.TokenExchange.Email,
			Email:    resp.TokenExchange.Email,
		},
	}, nil
}
