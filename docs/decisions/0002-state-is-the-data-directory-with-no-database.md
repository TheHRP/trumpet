---
title: "State is the data directory, with no database"
status: accepted
date: 2026-12-21
areas: ["state management","persistence","routing"]
---

# State is the data directory, with no database

## Context

A volunteer runs one command with a feed address and a disk budget. ARCHITECTURE.md rules out a database, a config file and any server. Recovery must work with stock tools.

## Decision

All persistent state lives in the client's data directory: datasets as plain files beside one small state file. The state file is a cache that the client rebuilds by rescanning the folder. No database, embedded or external, and no config file. There is no routing layer: the client speaks to BitTorrent peers and the DHT only and serves no HTTP.

## Alternatives considered

An embedded pure-Go store such as bbolt: adds a format that stock tools cannot read and that must be migrated.

## Consequences

The layout of the state file is still on the "Not yet specified" list in ARCHITECTURE.md and must be proposed there before code uses it. Anything the client needs after a restart must be recoverable from the folder.
