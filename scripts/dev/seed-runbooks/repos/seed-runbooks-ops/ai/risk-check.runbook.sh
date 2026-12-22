#!/bin/bash
# The seed's stub model reads hoop_stub_risk and answers with that risk level.
hoop_stub_risk='{{ .risk | type "select" | options "low" "medium" "high" | default "high" | description "Risk level the stub model answers" }}'
echo "the analyzer allowed this run (risk: $hoop_stub_risk)"
