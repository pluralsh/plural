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

## Requesting a temporary credential

`RequestTemporaryCredential` requests a `TemporaryCredential` by name on a cluster, waits for it to be approved, and returns
its token. The credential needs `sudoRequired: false`, as only a person can enter sudo mode:

```go
const consoleURL = "https://console.example.com"

token, err := client.RequestTemporaryCredential(ctx, console, "ci-migrations", "prod",
	client.WithReason("run the 2.4 database migration"),
	client.WithPollInterval(time.Minute), // 2 minutes by default
	client.WithOnRequest(func(request *client.TemporaryCredentialRequestFragment) {
		fmt.Println("waiting for approval:", client.TemporaryCredentialApprovalURL(consoleURL, request))
	}),
)
```

It blocks until someone responds to the request or it expires, a day later, so give `ctx` a deadline to wait for less. If the
request is denied, cancelled or expires, the error matches `ErrTemporaryCredentialDenied`, `ErrTemporaryCredentialCancelled`
or `ErrTemporaryCredentialExpired`. A scoped token needs `temporary_credential.write` and `cluster.read`.
