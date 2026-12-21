-- SPDX-License-Identifier: GPL-2.0-or-later
-- Copyright (C) 2026 The Wisping Authors
--
-- Full v1 schema, all tiers. See the design spec, section 3.

CREATE TABLE series (
  id     INTEGER PRIMARY KEY,
  target TEXT NOT NULL,
  source TEXT NOT NULL,
  UNIQUE (target, source)
);

-- One row per probe round. timings holds the successful attempts, sorted
-- ascending, as little-endian unsigned 32-bit microseconds.
CREATE TABLE raw (
  series  INTEGER NOT NULL,
  time    INTEGER NOT NULL,
  sent    INTEGER NOT NULL,
  lost    INTEGER NOT NULL,
  timings BLOB NOT NULL,
  PRIMARY KEY (series, time)
) WITHOUT ROWID;

-- tier: 1 = medium (10 minute buckets), 2 = long (2 hour buckets).
CREATE TABLE rollup (
  series INTEGER NOT NULL,
  tier   INTEGER NOT NULL,
  time   INTEGER NOT NULL,
  sent   INTEGER NOT NULL,
  lost   INTEGER NOT NULL,
  min    INTEGER,
  max    INTEGER,
  hist   BLOB NOT NULL,
  PRIMARY KEY (series, tier, time)
) WITHOUT ROWID;

CREATE TABLE rollup_state (
  series    INTEGER NOT NULL,
  tier      INTEGER NOT NULL,
  watermark INTEGER NOT NULL,
  PRIMARY KEY (series, tier)
) WITHOUT ROWID;

CREATE TABLE rollup_dirty (
  series INTEGER NOT NULL,
  tier   INTEGER NOT NULL,
  time   INTEGER NOT NULL,
  PRIMARY KEY (series, tier, time)
) WITHOUT ROWID;
