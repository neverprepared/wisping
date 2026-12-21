#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors
#
# Fails if a tracked source file lacks the SPDX licence header.
set -euo pipefail

fail=0
while IFS= read -r f; do
  if ! head -n 5 "$f" | grep -q "SPDX-License-Identifier: GPL-2.0-or-later"; then
    echo "missing SPDX header: $f"
    fail=1
  fi
done < <(git ls-files '*.go' '*.sql' '*.sh' '*.yml' '*.yaml' 'Makefile')
exit "$fail"
