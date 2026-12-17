# Local PingFederate for Development

Starts a local PingFederate OIDC provider whose policy releases `email`, `name`, and `groups` from `/idp/userinfo.openid` only (`includeUserInfoInIdToken: false`).

## Prerequisites

- Docker, `curl`, `jq`, `openssl`
- A Ping Identity DevOps evaluation key (`PING_IDENTITY_DEVOPS_USER` and `PING_IDENTITY_DEVOPS_KEY` in your shell or in the repo `.env`).

## Quick start

```bash
# 1. Start PingFederate (ports 9999 admin, 9031 OIDC issuer)
./scripts/pingfederate/run.sh

# 2. Configure the OIDC policy, OAuth client, and 4 test users
./scripts/pingfederate/setup.sh
```

`setup.sh` writes PingFederate's self-signed certificate to `scripts/pingfederate/pingfed.crt` (gitignored).

## Trust the certificate & point Hoop at PingFederate

- **Docker dev (`make run-dev`):** add `IDP_URI='https://hoop:hoop-secret@host.docker.internal:9031?groupsclaim=groups&scopes=groups'` to your `.env` (or configure **Settings → Authentication → PingFederate** in the web app after starting), then run:
  ```bash
  HOOPDEV_CA_CERT="$PWD/scripts/pingfederate/pingfed.crt" make run-dev
  ```
- **Local Go binary (`hoop start control-plane`):**
  - macOS: trust `scripts/pingfederate/pingfed.crt` in your login keychain (`security add-trusted-cert -r trustRoot -k ~/Library/Keychains/login.keychain-db scripts/pingfederate/pingfed.crt`).
  - Linux: export `SSL_CERT_FILE="$PWD/scripts/pingfederate/pingfed.crt"`.
  - Set `IDP_URI='https://hoop:hoop-secret@localhost:9031?groupsclaim=groups&scopes=groups'`, or configure **Settings → Authentication → PingFederate** in the web app (`https://localhost:9031`, client `hoop`, secret `hoop-secret`, custom scope `groups`).

## Test users

| Username | Password | Email | Groups |
|---|---|---|---|
| `alice` | `Alice123!` | `alice@example.com` | `admin`, `hoop-admins` |
| `bob` | `Bob12345!` | `bob@example.com` | `dba`, `desk-7` |
| `carol` | `Carol123!` | `carol@example.com` | *(none)* |
| `many` | `Many123!` | `many@example.com` | `1,201` groups (`desk-7-leads` + 1,200 generated) |

To test the consent screen (`Request for Approval`), re-run with `BYPASS_APPROVAL_PAGE=false ./scripts/pingfederate/setup.sh`.

## Stop

```bash
docker rm -f pingfederate
```
