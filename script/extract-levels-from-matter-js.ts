// Emits one specification level — the ids matter.js's model carries at one
// tagged release — as JSON on stdout, for parity/levels/<level>.json
// (ADR 0030 decision 5).
//
// Deliberately slim: it imports only what @matter/model exports at every
// tag from v0.13.0 on (Matter, ClusterModel, DeviceTypeModel,
// Specification), never the "effective" layer script/extract-from-matter-js.ts
// reads (RequirementResolver does not exist at v0.13.0). Ids only — no
// names, no text, no datatypes. `mandatory` lists what the element's own
// conformance makes unconditionally mandatory at the tag's cluster
// revision: conformance text "M", or "Rev >= vN" with N at most the
// cluster's ClusterRevision (BasicInformation.ConfigurationVersion at
// revision 6).
//
// Command ids are written by direction — requestCommands and
// responseCommands, and the same split under mandatory — from each
// command's effectiveDirection at the tag: an id can name a request at one
// tag and a response at another (Thermostat 2: a request at v0.13.0, a
// response at the pin), so a merged list would admit the other direction
// at the level. A command
// without a direction at the tag ends the run, naming it.
//
// Run inside a matter.js checkout at the tag (make generate-level TAG=…
// copies it there, as generate-matter-schema does for the main extractor).
import { ClusterModel, DeviceTypeModel, Matter, Specification } from "@matter/model";
import { execSync } from "node:child_process";

const sorted = (ids: Iterable<number>) => [...new Set(ids)].sort((a, b) => a - b);
function isMandatory(m: any, revision: number): boolean {
    if (m.conformance === undefined) return false;
    const text = `${m.conformance}`.trim();
    if (text === "M") return true;
    const rev = /^Rev >= v(\d+)$/.exec(text);
    return rev !== null && Number(rev[1]) <= revision;
}

// The provenance is required: a level without its tag and commit names a
// release it cannot prove it was extracted from, so a failed git call ends
// the run instead of writing tag and sourceCommit
// undefined.
let sourceCommit: string;
let tag: string;
try {
    sourceCommit = execSync("git rev-parse HEAD", { encoding: "utf8" }).trim();
    tag = execSync("git describe --tags --exact-match HEAD", { encoding: "utf8" }).trim();
} catch (e) {
    console.error("provenance:", (e as Error).message);
    process.exit(1);
}
if (!sourceCommit || !tag) {
    console.error(`provenance: commit ${JSON.stringify(sourceCommit)}, tag ${JSON.stringify(tag)}: both are required`);
    process.exit(1);
}

const deviceTypes: any[] = [];
for (const dt of Matter.deviceTypes as DeviceTypeModel[]) {
    if (typeof dt.id !== "number") continue;
    deviceTypes.push({ id: dt.id, revision: dt.revision });
}
deviceTypes.sort((a, b) => a.id - b.id);

const clusters: any[] = [];
for (const c of Matter.clusters as ClusterModel[]) {
    if (typeof c.id !== "number") continue;
    const features: any[] = [];
    for (const f of c.features as any[]) {
        // The bit is the FeatureMap field's constraint, never its position
        // in the list: feature bits are sparse.
        const bit = f.constraint === undefined ? NaN : Number(`${f.constraint}`);
        if (!Number.isInteger(bit)) throw new Error(`cluster ${c.id} feature ${f.name}: no bit`);
        features.push({ bit, code: f.name });
    }
    features.sort((a, b) => a.bit - b.bit);
    const ids = (ms: any[]) => sorted(ms.filter(m => typeof m.id === "number").map(m => m.id));
    const mand = (ms: any[]) => ids(ms.filter(m => isMandatory(m, c.revision)));
    const attributes = c.attributes as any[];
    const commands = c.commands as any[];
    const events = c.events as any[];
    const directed = (d: string) =>
        commands.filter(m => {
            if (typeof m.id !== "number") return false;
            const dir = m.effectiveDirection;
            if (dir !== "request" && dir !== "response") {
                throw new Error(`cluster ${c.id} command ${m.id} (${m.name}): direction ${JSON.stringify(dir)} at the tag`);
            }
            return dir === d;
        });
    const requests = directed("request");
    const responses = directed("response");
    clusters.push({
        id: c.id,
        revision: c.revision,
        features,
        attributes: ids(attributes),
        requestCommands: ids(requests),
        responseCommands: ids(responses),
        events: ids(events),
        mandatory: {
            attributes: mand(attributes),
            requestCommands: mand(requests),
            responseCommands: mand(responses),
            events: mand(events),
        },
    });
}
clusters.sort((a, b) => a.id - b.id);

const out = {
    matter: { revision: Specification.REVISION, tag, sourceCommit, method: "model" },
    deviceTypes,
    clusters,
};
process.stdout.write(JSON.stringify(out, null, 2) + "\n");
