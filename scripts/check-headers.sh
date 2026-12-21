#!/usr/bin/env bash
# SPDX-License-Identifier: GPL-2.0-or-later
# Copyright (C) 2026 The Wisping Authors
#
# Fails if a tracked source file lacks the SPDX licence header or the
# copyright line in its first 5 lines.
set -euo pipefail

fail=0
while IFS= read -r f; do
  if ! head -n 5 "$f" | grep -q "SPDX-License-Identifier: GPL-2.0-or-later"; then
    echo "missing SPDX header: $f"
    fail=1
  fi
  if ! head -n 5 "$f" | grep -q "Copyright (C) "; then
    echo "missing copyright line: $f"
    fail=1
  fi
done < <(git ls-files '*.go' '*.sql' '*.sh' '*.yml' '*.yaml' '*.service' 'Makefile')
exit "$fail"
