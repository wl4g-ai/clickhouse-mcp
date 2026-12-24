#!/usr/bin/env bash
set -euo pipefail

jq -e \
  --arg repo "$GITHUB_REPOSITORY" --arg pr "$PR_NUMBER" --arg head "$PREVIEW_HEAD" \
  --arg image "ghcr.io/${GITHUB_REPOSITORY,,}" \
  '.repo == $repo and .pr == $pr and .head == $head and .image == $image and
   (.tree | test("^[0-9a-f]{40}$")) and (.digest | test("^sha256:[0-9a-f]{64}$"))' \
  "$1" >/dev/null
