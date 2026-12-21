#!/bin/bash
# Broken on purpose: the action below has no closing braces, so the gateway
# lists this file with a template parse error.
echo "hello {{ .name | required "name is required"
