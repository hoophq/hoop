#!/bin/bash
# Three folders deep.
cat <<'HOOP_EOF'
restarting {{ .deployment | type "select" | options "api" "worker" "scheduler" | required "deployment is required" | description "Deployment to restart" }} in eu-west
HOOP_EOF
