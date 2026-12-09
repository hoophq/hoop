#!/usr/bin/env bash
# Configures the local PingFederate container started by run.sh:
#   - 4 users (alice=admin, bob=dba/desk-7, carol=no groups, many=1201 groups)
#   - HTML form login adapter + opaque reference access token manager
#   - OIDC policy serving email, name, and groups from /userinfo only
#     (includeUserInfoInIdToken: false)
#   - OAuth client "hoop" / "hoop-secret" (bypassApprovalPage: true by default)
#   - Exports the self-signed TLS certificate to scripts/pingfederate/pingfed.crt
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
ADMIN_CREDS="${PINGFED_ADMIN_CREDS:-administrator:2FederateM0re}"
ADMIN_API="${PINGFED_ADMIN_API:-https://localhost:9999/pf-admin-api/v1}"
ISSUER_URL="${PINGFED_ISSUER_URL:-https://localhost:9031}"
BYPASS_APPROVAL="${BYPASS_APPROVAL_PAGE:-true}"

command -v jq >/dev/null 2>&1 || { echo "error: jq is required" >&2; exit 1; }
command -v openssl >/dev/null 2>&1 || { echo "error: openssl is required" >&2; exit 1; }

api() {
  curl -skf -u "$ADMIN_CREDS" -H 'X-XSRF-Header: PingFederate' -H 'content-type: application/json' "$@"
}

upsert() {
  local path="$1" id="$2" body="$3"
  if api -X PUT "$ADMIN_API/$path/$id" -d "$body" >/dev/null 2>&1; then
    return 0
  fi
  api -X POST "$ADMIN_API/$path" -d "$body" >/dev/null
}

row() {
  printf '{"fields":[{"name":"Username","value":"%s"},{"name":"Password","value":"%s"},{"name":"Confirm Password","value":"%s"},{"name":"Relax Password Requirements","value":"true"}]}' "$1" "$2" "$2"
}

# 1. Password credential validator (4 test users)
upsert "passwordCredentialValidators" "simplepcv" "{\"id\":\"simplepcv\",\"name\":\"Simple PCV\",\"pluginDescriptorRef\":{\"id\":\"org.sourceid.saml20.domain.SimpleUsernamePasswordCredentialValidator\"},\"configuration\":{\"tables\":[{\"name\":\"Users\",\"rows\":[$(row alice Alice123!),$(row bob Bob12345!),$(row carol Carol123!),$(row many Many123!)]}]}}"

# 2. HTML Form IdP adapter
upsert "idp/adapters" "htmlform" '{"id":"htmlform","name":"HTML Form","pluginDescriptorRef":{"id":"com.pingidentity.adapters.htmlform.idp.HtmlFormIdpAuthnAdapter"},"configuration":{"tables":[{"name":"Credential Validators","rows":[{"fields":[{"name":"Password Credential Validator Instance","value":"simplepcv"}]}]}],"fields":[{"name":"Challenge Retries","value":"3"},{"name":"Login Template","value":"html.form.login.template.html"}]},"attributeContract":{"coreAttributes":[{"name":"policy.action"},{"name":"username","pseudonym":true}],"extendedAttributes":[]}}'

# 3. Opaque access token manager
upsert "oauth/accessTokenManagers" "default" '{"id":"default","name":"default","pluginDescriptorRef":{"id":"org.sourceid.oauth20.token.plugin.impl.ReferenceBearerAccessTokenManagementPlugin"},"configuration":{"fields":[{"name":"Token Length","value":"28"},{"name":"Token Lifetime","value":"120"},{"name":"Lifetime Extension Threshold Percentage","value":"30"},{"name":"RPC Timeout","value":"500"}]},"attributeContract":{"extendedAttributes":[{"name":"username"}]}}'

# 4. Enable OGNL expressions
api -X PUT "$ADMIN_API/configStore/org.sourceid.common.ExpressionManager/evaluateExpressions" \
  -d '{"id":"evaluateExpressions","type":"STRING","stringValue":"true"}' >/dev/null

# 5. Scopes (openid, profile, email, groups)
api "$ADMIN_API/oauth/authServerSettings" \
  | jq '.scopes = [{"name":"openid","description":"OpenID Connect"},{"name":"profile","description":"Profile"},{"name":"email","description":"Email"},{"name":"groups","description":"Groups"}] | .defaultScopeDescription = "hoop"' \
  | api -X PUT "$ADMIN_API/oauth/authServerSettings" -d @- >/dev/null

# 6. OIDC policy: email, name, groups served at /userinfo only (includeUserInfoInIdToken: false)
GROUPS_OGNL='#u=#this.get("username").toString(), #u=="alice" ? {"admin","hoop-admins"} : (#u=="bob" ? {"dba","desk-7"} : (#u=="many" ? (#l=new java.util.ArrayList(), #l.add("desk-7-leads"), #s="0123456789", #s.toCharArray().{#a=#this, #s.toCharArray().{#b=#this, #s.toCharArray().{#c=#this, #l.add("corp-group-"+#a+#b+#c)}}}, #s.toCharArray().{#a=#this, #s.toCharArray().{#b=#this, #l.add("desk-team-"+#a+#b), #l.add("env-role-"+#a+#b)}}, #l) : {}))'

POLICY_BODY="$(jq -n --arg groups "$GROUPS_OGNL" '{
  id: "hoop",
  name: "hoop",
  accessTokenManagerRef: {id: "default"},
  includeUserInfoInIdToken: false,
  includeSriInIdToken: false,
  includeSHashInIdToken: false,
  returnIdTokenOnRefreshGrant: true,
  attributeContract: {
    coreAttributes: [{name: "sub"}],
    extendedAttributes: [{name: "email"}, {name: "name"}, {name: "groups", multiValued: true}]
  },
  attributeMapping: {
    attributeContractFulfillment: {
      sub: {source: {type: "TOKEN"}, value: "username"},
      email: {source: {type: "EXPRESSION"}, value: "#this.get(\"username\") + \"@example.com\""},
      name: {source: {type: "EXPRESSION"}, value: "#this.get(\"username\").toString().substring(0,1).toUpperCase() + #this.get(\"username\").toString().substring(1)"},
      groups: {source: {type: "EXPRESSION"}, value: $groups}
    }
  },
  scopeAttributeMappings: {
    email: {values: ["email"]},
    profile: {values: ["name"]},
    groups: {values: ["groups"]}
  }
}')"
upsert "oauth/openIdConnect/policies" "hoop" "$POLICY_BODY"

# 7. OAuth client
CLIENT_BODY="$(jq -n --argjson bypass "$BYPASS_APPROVAL" '{
  clientId: "hoop",
  name: "hoop",
  enabled: true,
  bypassApprovalPage: $bypass,
  clientAuth: {type: "SECRET", secret: "hoop-secret"},
  redirectUris: [
    "http://localhost:8009/api/callback",
    "http://127.0.0.1:8009/api/callback",
    "http://host.docker.internal:8009/api/callback"
  ],
  grantTypes: ["AUTHORIZATION_CODE", "REFRESH_TOKEN", "RESOURCE_OWNER_CREDENTIALS"],
  restrictScopes: false,
  defaultAccessTokenManagerRef: {id: "default"},
  oidcPolicy: {policyGroup: {id: "hoop"}, grantAccessSessionRevocationApi: false}
}')"
upsert "oauth/clients" "hoop" "$CLIENT_BODY"

# 8. Token and grant mappings
upsert "oauth/accessTokenMappings" "default" '{"context":{"type":"DEFAULT"},"accessTokenManagerRef":{"id":"default"},"attributeContractFulfillment":{"username":{"source":{"type":"OAUTH_PERSISTENT_GRANT"},"value":"USER_KEY"}}}'
upsert "oauth/idpAdapterMappings" "htmlform" '{"id":"htmlform","idpAdapterRef":{"id":"htmlform"},"attributeContractFulfillment":{"USER_KEY":{"source":{"type":"ADAPTER"},"value":"username"},"USER_NAME":{"source":{"type":"ADAPTER"},"value":"username"}}}'
upsert "oauth/resourceOwnerCredentialsMappings" "simplepcv" '{"id":"simplepcv","passwordValidatorRef":{"id":"simplepcv"},"attributeContractFulfillment":{"USER_KEY":{"source":{"type":"PASSWORD_CREDENTIAL_VALIDATOR"},"value":"username"}}}'

# 9. Export self-signed server certificate
CERT_PATH="$SCRIPT_DIR/pingfed.crt"
openssl s_client -connect localhost:9031 -showcerts </dev/null 2>/dev/null \
  | openssl x509 -outform PEM > "$CERT_PATH"

# 10. Smoke-check /userinfo for alice and many
ALICE_TOK="$(curl -skf -X POST "$ISSUER_URL/as/token.oauth2" -u hoop:hoop-secret \
  -d 'grant_type=password&username=alice&password=Alice123!&scope=openid+profile+email+groups' | jq -er '.access_token')"
MANY_TOK="$(curl -skf -X POST "$ISSUER_URL/as/token.oauth2" -u hoop:hoop-secret \
  -d 'grant_type=password&username=many&password=Many123!&scope=openid+profile+email+groups' | jq -er '.access_token')"

echo "PingFederate configured:"
echo -n "  alice /userinfo -> "
curl -skf "$ISSUER_URL/idp/userinfo.openid" -H "Authorization: Bearer $ALICE_TOK" | jq -ce '{sub, email, name, groups}'
echo -n "  many  /userinfo -> "
curl -skf "$ISSUER_URL/idp/userinfo.openid" -H "Authorization: Bearer $MANY_TOK" | jq -ce '{sub, email, name, groups_count: (.groups | length)}'
echo ""
echo "Test users:"
echo "  alice / Alice123!   -> alice@example.com  (admin, hoop-admins)"
echo "  bob   / Bob12345!   -> bob@example.com    (dba, desk-7)"
echo "  carol / Carol123!   -> carol@example.com  (no groups)"
echo "  many  / Many123!    -> many@example.com   (1201 groups: desk-7-leads + 1200 generated)"
echo ""
echo "Certificate exported to: $CERT_PATH"
echo "Run Hoop with:"
echo "  IDP_URI='https://hoop:hoop-secret@localhost:9031?groupsclaim=groups&scopes=groups'"
echo "  HOOPDEV_CA_CERT='$CERT_PATH'  # for make run-dev (or SSL_CERT_FILE on Linux)"
