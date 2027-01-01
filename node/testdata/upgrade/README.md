# Databases of released nodes

Each `<tag>-<variant>.db.gz` was written by the node of that release; before
v0.8.4 by its stores. The `.json` beside it has the origin (tag, commit,
command, date) and what the release had stored; `.keys.json.gz` has the keys.
All keys and names were made for the fixture.

Every fixture holds two fabrics with identities and access control lists, group
key sets and the key map, five bridged devices of which one (`lamp:2`) was
removed, so that its endpoint number is free, a NodeLabel, a location, the
UniqueID, the counters, a subscription (in v0.1.0 in a table no later release
reads) and two resumption records. Later ones
add what their release brought: a lock with its PIN, thermostat presets, OTA
state, ICD registrations, Wi-Fi networks, a TLS endpoint, a pending and a
removed fabric, a nonvolatile attribute, a host's secret. `leftOut` names what a
release could not write.

The certificates of v0.1.0, v0.2.0 and v0.3.1 are valid from 2026-01-01 to
2036-12-30, those of the later releases from 2025-01-01 to 2035-12-30. The tests
open sessions with them at the time of the machine, so the fixtures are to be
regenerated before then.

`controller/testdata/upgrade/README.md` says when a fixture is added and how;
`script/upgradefixtures/README.md` has the programs.
