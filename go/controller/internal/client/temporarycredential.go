package client

import (
	"context"
	"fmt"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	console "github.com/pluralsh/plural/go/client"
	internalerror "github.com/pluralsh/plural/go/controller/internal/errors"
)

// GetTemporaryCredential fetches a temporary credential by id, or by name if no id is given.
// It returns a Kubernetes not found error if the credential does not exist.
func (c *client) GetTemporaryCredential(ctx context.Context, id, name *string) (*console.TemporaryCredentialFragment, error) {
	var (
		credential   *console.TemporaryCredentialFragment
		resourceName string
		err          error
	)

	switch {
	case id != nil:
		resourceName = *id
		var response *console.GetTemporaryCredential
		response, err = c.consoleClient.GetTemporaryCredential(ctx, *id)
		if response != nil {
			credential = response.TemporaryCredential
		}
	case name != nil:
		resourceName = *name
		var response *console.GetTemporaryCredentialByName
		response, err = c.consoleClient.GetTemporaryCredentialByName(ctx, *name)
		if response != nil {
			credential = response.TemporaryCredential
		}
	default:
		return nil, fmt.Errorf("no id or name specified")
	}

	if internalerror.IsNotFound(err) || (err == nil && credential == nil) {
		return nil, errors.NewNotFound(schema.GroupResource{}, resourceName)
	}
	if err != nil {
		return nil, err
	}

	return credential, nil
}

func (c *client) UpsertTemporaryCredential(ctx context.Context, attr console.TemporaryCredentialAttributes) (*console.TemporaryCredentialFragment, error) {
	response, err := c.consoleClient.UpsertTemporaryCredential(ctx, attr)
	if err != nil {
		return nil, err
	}

	return response.UpsertTemporaryCredential, nil
}

func (c *client) DeleteTemporaryCredential(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("no id specified")
	}

	_, err := c.consoleClient.DeleteTemporaryCredential(ctx, id)
	return err
}
