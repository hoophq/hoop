#!/bin/bash
# Declared third, second, first: the order attribute puts them first, second, third.
cat <<'HOOP_EOF'
third  = {{ .third_input | type "text" | order "3" | description "order 3" }}
second = {{ .second_input | type "text" | order "2" | description "order 2" }}
first  = {{ .first_input | type "text" | order "1" | description "order 1" }}
HOOP_EOF
