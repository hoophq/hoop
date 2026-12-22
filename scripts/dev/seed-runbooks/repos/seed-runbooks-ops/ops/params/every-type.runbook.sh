#!/bin/bash
# One input per type the runner supports. All optional.
{{ .secret | type "password" | description "Sent as the SEED_SECRET env var" | asenv "SEED_SECRET" }}
cat <<'HOOP_EOF'
text     = {{ .text_value | type "text" | description "Free text" | placeholder "anything" }}
number   = {{ .number_value | type "number" | description "A number" | placeholder "42" }}
tel      = {{ .tel_value | type "tel" | description "A phone number" }}
time     = {{ .time_value | type "time" | description "A time of day" }}
date     = {{ .date_value | type "date" | description "A date" }}
url      = {{ .url_value | type "url" | description "A URL" | placeholder "https://example.com" }}
email    = {{ .email_value | type "email" | description "An email address" }}
select   = {{ .select_value | type "select" | options "red" "green" "blue" | description "One of three colors" }}
textarea =
{{ .textarea_value | type "textarea" | description "Several lines" }}
file     =
{{ .file_value | type "file" | description "A small text file" }}
HOOP_EOF
echo "password = ${#SEED_SECRET} characters"
