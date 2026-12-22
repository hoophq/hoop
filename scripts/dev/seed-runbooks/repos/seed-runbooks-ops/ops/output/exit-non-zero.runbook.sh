#!/bin/bash
# Fails with exit code 3 and a line on stderr.
echo "starting"
echo "something went wrong" >&2
exit 3
