#!/bin/bash
# Minimum and maximum length.
cat <<'HOOP_EOF'
code     = {{ .code | type "text" | minlength "3" | maxlength "8" | required "code is required" | description "3 to 8 characters" }}
username = {{ .username | type "text" | minlength "2" | description "At least 2 characters" }}
comment  = {{ .comment | type "textarea" | maxlength "20" | description "At most 20 characters" }}
HOOP_EOF
