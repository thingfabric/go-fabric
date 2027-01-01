# Upgrade fixtures

Databases that released versions of the module wrote, and the programs that
wrote them. `node/testdata/upgrade/` holds those of a node,
`controller/testdata/upgrade/` those of a controller. The tests
`TestUpgrade…` in both packages open a copy of each with the code of today.

## Regenerate one

```sh
script/upgradefixtures/generate.sh node v0.23.0 sealed
script/upgradefixtures/generate.sh controller v0.36.1            # the variant is "clear"
script/upgradefixtures/generate.sh controller v0.36.1 after-v0.37.0
```

The script takes the tag's tree from git, builds the generator against it in a
module of its own with the tag's own requirements, runs it and stores three
files: `<tag>-<variant>.db.gz`, `<tag>-<variant>.json` (the origin and what was
stored) and `<tag>-<variant>.keys.json.gz` (the keys, all of them made for the
fixture). Every state is written by the released code. A regenerated fixture has
new keys and identifiers, so it replaces all three files.

Variants: `clear` and `sealed` (with a `store.Sealer`, from v0.23.0 on),
`intermediate` (a controller whose authority issues under an intermediate
certificate), `after-<tag>` (a controller's database the release `<tag>` had
opened before; the fixture of `<tag>` must exist).

## The programs

They stand under `testdata/`, so that neither the build nor the linters of the
module take them: each is compiled against an old release only. A file with a
`// releases:` line is for the releases it names, every other one for all.

| Directory | Releases |
| --- | --- |
| `common` | all: the JSON of the expectations, the output files |
| `credentials` | run on v0.4.0, the first release that issues certificates, for the three before it |
| `early` | a node of v0.1.0, v0.2.0, v0.3.1, through the store |
| `live` | a node from v0.8.4 on, commissioned over loopback UDP |
| `stack` | a controller of v0.4.0 |
| `controller` | a controller from v0.13.0 on |
| `controlstore` | both: reads the closed database back for the expectation |

## Add one

When a release changed the schema of a store or the format of a stored value.
`controller/testdata/upgrade/README.md` has the steps.
