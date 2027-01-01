# Databases of released controllers

Each `<tag>-<variant>.db.gz` was written by the controller of that release.
The `.json` beside it has the origin (tag, commit, command, date) and what the
release had stored; `.keys.json.gz` has the keys, codes and node images. All
keys and names were made for the fixture.

Every fixture holds the certificate authority, the fabric and two commissioned
nodes with their values and DataVersions, the second one disabled. From v0.13.0
on the second node has an ICD registration; from v0.23.0 on there are onboarding
codes and a group with its key set; from v0.36.1 on there is a consent to a
software update. `v0.36.1-after-v0.37.0` is the database of `v0.37.0-clear` on
which v0.36.1 then paired a third node. `leftOut` names what a release could not
write. No release from v0.13.0 to v0.37.0 lets a controller's host ask for an
intermediate certificate.

The certificates of v0.4.0 are valid from 2026-01-01 to 2036-12-30, those of the
later releases from 2025-01-01 to 2035-12-30. The tests run at a fixed time.

## When a fixture is added

- **The schema of a store changes.** `TestUpgradeFixtureOfTheNewestLayout`
  fails: name the layout and the release that is to bring it in
  `pendingLayout`. When that release is tagged, write its fixtures, move
  `fixtureLayout` and `fixtureRelease`, and empty `pendingLayout`. The test fails
  when the next release comes without them.
- **The format of a stored value changes** — the JSON of a setting, the key of
  one, an entry of the node registry — without a schema step. No test sees this:
  write a fixture of the last release with the old format, in the change itself.
- **A release stores something new** that an update must keep: a fixture of that
  release, with the value in its expectation and a check in the test.

Add the tag's differences to the programs in `script/upgradefixtures/testdata`
(its README names them), then

```sh
script/upgradefixtures/generate.sh node <tag>
script/upgradefixtures/generate.sh node <tag> sealed
script/upgradefixtures/generate.sh controller <tag>
```

A fixture is never changed to make a test pass. A loss an update causes stays
in the test as a skipped case that names it, until it is repaired.
