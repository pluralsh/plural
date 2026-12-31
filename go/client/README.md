# console client
Plural Console GraphQL client

## How to use

Execute the following command

```
$ make generate
```

## Authenticating with a federated credential

`NewFederatedClient` exchanges an external OIDC token for a short lived console token through a `FederatedCredential`, and
renews it as needed:

```go
console, err := client.NewFederatedClient(
	"https://console.example.com",
	"ci-bot@example.com", // the user of the FederatedCredential
	client.SubjectTokenFile("/var/run/secrets/plural/token"),
)
```

Use `NewFederatedTokenSource` for the token itself, or an `http.Client` for the REST API.
