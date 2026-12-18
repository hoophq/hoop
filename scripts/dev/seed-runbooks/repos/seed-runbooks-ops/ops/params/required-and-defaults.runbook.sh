#!/bin/bash
# Required inputs, defaults and placeholders.
cat <<'HOOP_EOF'
service  = {{ .service | type "text" | required "service is required" | description "Service to check" | placeholder "billing-api" }}
replicas = {{ .replicas | type "number" | default "3" | description "Defaults to 3" }}
env      = {{ .env | type "select" | options "dev" "staging" "prod" | default "staging" | description "Defaults to staging" }}
note     = {{ .note | type "textarea" | required "note is required" | description "Why you run it" }}
HOOP_EOF
