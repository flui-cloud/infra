# Certificate webhook

One DNS-01 solver for [cert-manager](https://cert-manager.io) that works with every provider whose module can write DNS records. It runs inside the cluster that needs the certificate, starts the provider's module for each challenge and never calls Flui.

An issuer names the provider and a Secret:

```yaml
dns01:
  webhook:
    groupName: acme.flui.cloud
    solverName: dns01
    config:
      provider: hetzner
      credentialSecretRef:
        name: flui-dns-hetzner
```

- The Secret lives in the namespace of cert-manager. Its keys are the keys of the fields in the module's connection form (`token` for Hetzner), secret or not. Other keys are ignored.
- `deploy/access.yaml` lets the webhook read one Secret for each provider, `flui-dns-<provider>`, and no other. A Secret of another name has to be added there.
- Only a ClusterIssuer, or an Issuer in the namespace of cert-manager, can use it.
- Only TXT values of names that begin with `_acme-challenge` are added or removed, and never the values it did not add.
- A challenge it refuses can still be deleted, because nothing was written for it. If the Secret is removed while a challenge is open, the challenge can be deleted too and its TXT value stays in the domain.

## Adding a provider

Once its module offers `dns.records`, `dns.create` and `dns.delete`, add the provider to `providers`, which says what the image holds, and its Secret to `deploy/access.yaml`. The tests fail while one of the two is missing.

## Working on it

This is a Go module of its own, so that the provider modules do not inherit the Kubernetes libraries. From this folder:

```sh
go test -race ./...
```

From the root of the repository:

```sh
docker buildx build --platform linux/amd64,linux/arm64 -f certificate-webhook/Dockerfile .
```

`deploy/` needs cert-manager to be running already: it issues the certificate the webhook answers with.
