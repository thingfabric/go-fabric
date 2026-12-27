// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors. Portions derived from matter.js, Copyright 2022-2026 Matter.js Authors, Apache-2.0.
//
// Emits @matter/model's MatterDefinition tree as JSON on stdout for
// parity/schema.json: device types with their cluster requirements, clusters
// with attributes, commands and events. It ports parts of matter.js: the
// member identity of packages/model/src/models/Model.ts and its siblings below.
//
// Two layers, kept apart on purpose. The raw layer (every key the extract
// carried before the "effective" additions) is the element files' own text,
// merged base-first for derived clusters exactly as before, so the parity
// tests that read it keep reading the same bytes. The resolved layer is
// matter.js's operational model (Matter, @matter/model) read through its own
// inheritance: each attribute, command, event and feature gains an
// "effective" object, each cluster its "datatypes" (and "base" when it
// derives from one), and the snapshot a "globalDatatypes" list. That is what
// script/clustergen generates cluster definitions from — see
// docs/adr/0013-generated-cluster-definitions.md. A third, device-type layer
// gives each device type an "effective" object (its requirement tree,
// conditions and composition as matter.js's device type validation reads
// them), the snapshot "baseDeviceTypes", and each cluster its
// "classification" — see the section at the end and
// docs/adr/0016-device-type-validation.md. An order layer gives each
// cluster its "attributeOrder" and the snapshot "globalAttributeOrder":
// attribute ids in the order matter.js serves them — see "Order layer".
//
// With the arguments "--custom <bundle> <sources>" it emits the clusters of
// matterjs-server's custom-clusters package instead, for parity/custom.json —
// see "Custom clusters".
import {
    ClusterModel,
    ConditionModel,
    DatatypeModel,
    DeviceTypeModel,
    ElementTag,
    Matter,
    MatterDefinition,
    MatterModel,
    RequirementResolver,
    Scope,
    Specification,
    ValueModel,
} from "@matter/model";
import { execSync } from "node:child_process";
import { readFileSync, readdirSync, realpathSync } from "node:fs";
import { join, relative, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";

// ReqOut is one cluster requirement of a device type: which cluster the
// Device Library specifies for the type, on which side (server/client), and
// under which conformance. These become schema.DeviceTypeServerClusters
// (schema/devicetypes.go, generated), the oracle that decides whether an
// endpoint of a given device type may mount a cluster as a server.
interface ReqOut {
    id: number;
    name: string;
    element: string;
    conformance?: string;
}

interface DeviceTypeOut {
    id: number;
    name: string;
    classification?: string;
    revision: number;
    requirements: ReqOut[];
}

interface AttrOut {
    id: number;
    name: string;
    type?: string;
    conformance?: string;
    access?: string;
    constraint?: string;
    quality?: string;
    default?: any;
}

interface CmdOut {
    id: number;
    name: string;
    direction?: string;
    conformance?: string;
    response?: string;
}

interface EvtOut {
    id: number;
    name: string;
    priority?: string;
    conformance?: string;
}

interface ClusterOut {
    id: number;
    name: string;
    revision: number;
    featureMap: number;
    attributes: AttrOut[];
    commands: CmdOut[];
    events: EvtOut[];
    features?: { name: string; conformance?: string; description?: string; bit?: number }[];
}

// custom are the arguments of the custom mode, undefined in the standard one.
const custom =
    process.argv[2] === "--custom" ? { bundle: resolve(process.argv[3]), sources: resolve(process.argv[4]) } : undefined;

const out = {
    matter: {
        revision: undefined as string | undefined,
        specificationVersion: undefined as number | undefined,
        interactionModelRevision: undefined as number | undefined,
        dataModelRevision: undefined as number | undefined,
        sourceCommit: undefined as string | undefined,
    },
    deviceTypes: [] as DeviceTypeOut[],
    clusters: [] as ClusterOut[],
};

// Matter spec metadata, straight off the @matter/model package export so the
// snapshot records which spec revision the schema was extracted at.
out.matter.revision = Specification.REVISION;
out.matter.specificationVersion = Specification.SPECIFICATION_VERSION;
out.matter.interactionModelRevision = Specification.INTERACTION_MODEL_REVISION;
out.matter.dataModelRevision = Specification.DATA_MODEL_REVISION;

// Record the matter.js HEAD commit the snapshot was extracted from: the pin
// every citation, parity test and pin lift is read against. This script runs
// inside the matter.js checkout, so HEAD is matter.js's. Deterministic:
// changes only when the matter.js source does.
out.matter.sourceCommit = sourceCommit();

// sourceCommit returns the checkout's HEAD, and ends the run without a
// snapshot when there is none to name or the tree is not that commit: a
// snapshot with no sourceCommit has no pin, and one extracted from a tree
// with local changes names a commit it does not describe. The one expected
// difference is this script's own copy in the tree (and the form esbuild
// transpiles it to, beside it; in the custom mode also the bundle). What git ignores — the build output the
// model is imported from — is not seen here: make generate-matter-schema
// builds packages/model at the checkout's HEAD before it runs this script;
// a run by hand builds it first as the usage block at the
// end says.
function sourceCommit(): string {
    const git = (args: string) => execSync(`git ${args}`, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"] });
    let commit: string;
    let top: string;
    let status: string;
    try {
        commit = git("rev-parse --verify HEAD").trim();
        top = git("rev-parse --show-toplevel").trim();
        // -z: one NUL-terminated "XY <path>" record per entry, the path
        // verbatim and relative to the top level (git-status(1), porcelain
        // format version 1); a rename is followed by its source path.
        status = git("status --porcelain=v1 -z --untracked-files=all");
    } catch (e) {
        console.error("source commit: no matter.js commit to record —", (e as Error).message.trim());
        process.exit(1);
    }
    const inTree = (path: string) => relative(realpathSync(top), realpathSync(path));
    const self = inTree(fileURLToPath(import.meta.url)).replace(/\.m[tj]s$/, "");
    const bundle = custom && inTree(custom.bundle);
    const changed: string[] = [];
    const records = status.split("\0");
    for (let i = 0; i < records.length; i++) {
        const rec = records[i];
        if (rec === "") continue;
        const xy = rec.slice(0, 2);
        const path = rec.slice(3);
        if (xy[0] === "R" || xy[0] === "C") i++; // the source path of a rename or copy
        if (xy === "??" && (path === self + ".mts" || path === self + ".mjs" || path === bundle)) continue;
        changed.push(`${xy} ${path}`);
    }
    if (changed.length) {
        console.error(
            `source commit: the checkout differs from HEAD ${commit}; the snapshot would name a commit it was not extracted from. ` +
                "Commit, stash or remove:\n  " + changed.join("\n  "),
        );
        process.exit(1);
    }
    return commit;
}

function jsonable(v: any): any {
    if (typeof v === "bigint") return v.toString();
    if (Array.isArray(v)) return v.map(jsonable);
    if (typeof v === "object" && v !== null) {
        const o: any = {};
        for (const k of Object.keys(v)) o[k] = jsonable(v[k]);
        return o;
    }
    return v;
}

const root: any = MatterDefinition;
const children: any[] = root.children ?? [];

// Index every named top-level element so a cluster declared as
// `{ name, id, type: "Base" }` (e.g. the ConcentrationMeasurement /
// ResourceMonitoring families) resolves its inherited ClusterRevision +
// members from the base. Without this, type-inheriting clusters collapse to
// revision 1 with empty attribute lists when matter.js HEAD declares them by
// reference instead of inline.
const byName = new Map<string, any>();
for (const c of children) if (c.name && !byName.has(c.name)) byName.set(c.name, c);

// Merge inherited children: base first, then own overrides, keyed by
// (tag, id|name, discriminator) — see keyOf below.
function resolvedChildren(node: any, seen: Set<string> = new Set()): any[] {
    let base: any[] = [];
    if (node.type && byName.has(node.type) && !seen.has(node.type)) {
        seen.add(node.type);
        base = resolvedChildren(byName.get(node.type), seen);
    }
    // Two elements are the same member only when matter.js's own model treats
    // them as one. Model.key is the effective id plus a per-tag discriminator
    // (../matter.js/packages/model/src/models/Model.ts:195), and exactly two
    // tags define one: a command's direction — request and response commands
    // share an id, and a command that omits `direction` is discriminated by
    // the "...Response" naming convention (models/CommandModel.ts:64) — and a
    // requirement's element type, so a cluster required on both the server and
    // the client side stays two entries (models/RequirementModel.ts:24).
    // Keying on (tag, id) alone collapses each such pair onto one survivor,
    // silently dropping members: Groups (0x0004) keeps six of its ten commands.
    const discriminatorOf = (ch: any): string => {
        if (ch.tag === "command") {
            if (ch.direction !== undefined) return String(ch.direction);
            return typeof ch.name === "string" && ch.name.endsWith("Response") ? "response" : "request";
        }
        if (ch.tag === "requirement" && ch.element !== undefined) return String(ch.element);
        return "";
    };
    const keyOf = (ch: any) => `${ch.tag}:${typeof ch.id === "number" ? ch.id : ch.name}:${discriminatorOf(ch)}`;
    const merged = new Map<string, any>();
    for (const ch of base) merged.set(keyOf(ch), ch);
    for (const ch of (node.children ?? [])) merged.set(keyOf(ch), ch); // own wins
    return [...merged.values()];
}

for (const c of children) {
    if (c.tag === "deviceType" && typeof c.id === "number") {
        let rev = 1;
        const kids = resolvedChildren(c);
        const desc = kids.find((ch: any) => ch.tag === "requirement" && ch.name === "Descriptor");
        if (desc) {
            const dtList = desc.children?.find((ch: any) => ch.name === "DeviceTypeList");
            if (dtList?.default?.[0]?.revision) rev = dtList.default[0].revision;
        }
        // Cluster requirements carry a numeric id; the nested per-attribute /
        // per-command / per-feature requirements do not and are skipped.
        const requirements: ReqOut[] = [];
        for (const ch of kids) {
            if (ch.tag !== "requirement" || typeof ch.id !== "number" || !ch.element) continue;
            requirements.push({ id: ch.id, name: ch.name, element: ch.element, conformance: ch.conformance });
        }
        requirements.sort((a, b) => a.id - b.id || a.element.localeCompare(b.element));
        out.deviceTypes.push({
            id: c.id,
            name: c.name,
            classification: c.classification,
            revision: rev,
            requirements,
        });
    } else if (c.tag === "cluster" && typeof c.id === "number") {
        let rev = 1;
        let featureMap = 0;
        const attributes: AttrOut[] = [];
        const commands: CmdOut[] = [];
        const events: EvtOut[] = [];
        const features: { name: string; conformance?: string; description?: string; bit?: number }[] = [];
        for (const ch of resolvedChildren(c)) {
            if (ch.tag === "attribute") {
                if (ch.id === 0xFFFD || ch.name === "ClusterRevision") {
                    if (ch.default !== undefined) rev = ch.default;
                }
                if (ch.id === 0xFFFC || ch.name === "FeatureMap") {
                    if (typeof ch.default === "number") featureMap = ch.default;
                    for (const f of (ch.children ?? [])) {
                        if (f.tag === "field") {
                            // `constraint` is the bit POSITION, which is NOT the
                            // field's index in this list: feature bits are sparse
                            // (DoorLock has no bit 3 and no bit 9), so deriving a
                            // bit from array order mislabels every feature after
                            // the first gap. Recording it is what lets a
                            // conformance check read the position instead of
                            // assuming one.
                            const bit = f.constraint === undefined ? undefined : Number(f.constraint);
                            features.push({
                                name: f.name,
                                conformance: f.conformance,
                                description: f.description,
                                bit: Number.isInteger(bit) ? bit : undefined,
                            });
                        }
                    }
                }
                if (typeof ch.id === "number") {
                    attributes.push({
                        id: ch.id,
                        name: ch.name,
                        type: ch.type,
                        conformance: ch.conformance,
                        access: ch.access,
                        constraint: ch.constraint,
                        quality: ch.quality,
                        default: ch.default !== undefined ? jsonable(ch.default) : undefined,
                    });
                }
            } else if (ch.tag === "command" && typeof ch.id === "number") {
                commands.push({ id: ch.id, name: ch.name, direction: ch.direction, conformance: ch.conformance, response: ch.response });
            } else if (ch.tag === "event" && typeof ch.id === "number") {
                events.push({ id: ch.id, name: ch.name, priority: ch.priority, conformance: ch.conformance });
            }
        }
        attributes.sort((a, b) => a.id - b.id);
        commands.sort((a, b) => a.id - b.id);
        events.sort((a, b) => a.id - b.id);
        out.clusters.push({ id: c.id, name: c.name, revision: rev, featureMap, attributes, commands, events, features });
    }
}

out.deviceTypes.sort((a, b) => a.id - b.id);
out.clusters.sort((a, b) => a.id - b.id);

// ---------------------------------------------------------------------------
// Resolved layer.
//
// Every value below is read through matter.js's operational model rather than
// the element text: ClusterModel.attributes / commands / events / datatypes
// include what a cluster inherits from its base (ModeBase, OperationalState,
// ConcentrationMeasurement, ResourceMonitoring, AlarmBase, …), and the
// effective* accessors (packages/model/src/models/ValueModel.ts) walk the
// shadow chain an override leaves partial. Aspects are emitted as matter.js's
// own ASTs (Conformance.ast, the Access / Quality / Constraint fields), so the
// Go side evaluates the same structure matter.js evaluates instead of
// re-parsing the text.

// declaredType is the type the element text states, found by walking the
// shadow chain: a derived cluster's override (RvcRunMode.SupportedModes)
// states no type and takes its base's (ModeBase.SupportedModes, "list").
function declaredType(m: any): string | undefined {
    const seen = new Set<any>();
    let x = m;
    while (x !== undefined && x.type === undefined && !seen.has(x)) {
        seen.add(x);
        x = x.shadow;
    }
    if (x?.type !== undefined || custom === undefined) return x?.type;
    // An element made by a decorator states no type: a datatype it is based on
    // names it, read through operationalBase as matterjs-server's python
    // generator does (typeNameOf,
    // python_client/scripts/generate-python-clusters.ts:361-376 at 9df552b),
    // here for every base; a list's base is a nameless model of its own.
    const base = m.operationalBase;
    if (base instanceof DatatypeModel) return base.name;
    return m.effectiveMetatype === "array" ? m.primitiveBase?.name : undefined;
}

// effectiveDefault is the default the shadow chain states, as jsonable.
function effectiveDefault(m: any): any {
    const seen = new Set<any>();
    let x = m;
    while (x !== undefined && !seen.has(x)) {
        if (x.default !== undefined) return jsonable(x.default);
        seen.add(x);
        x = x.shadow;
    }
    return undefined;
}

function conformanceOut(c: any): any {
    if (c === undefined || c.isEmpty) return undefined;
    return { text: String(c), ast: jsonable(c.ast) };
}

function accessOut(a: any): any {
    const o: any = {};
    for (const k of ["rw", "readPriv", "writePriv", "fabric", "timed"]) {
        if (a?.[k] !== undefined) o[k] = a[k];
    }
    return Object.keys(o).length ? o : undefined;
}

const qualityFlags = [
    "nullable", "nonvolatile", "fixed", "scene", "reportable", "changesOmitted",
    "singleton", "quieter", "largeMessage", "diagnostics", "atomic",
];

function qualityOut(q: any): any {
    const o: any = {};
    for (const k of qualityFlags) {
        if (q?.[k] === true) o[k] = true;
    }
    return Object.keys(o).length ? o : undefined;
}

// constraintOut keeps the structure matter.js parses a constraint into
// (packages/model/src/aspects/Constraint.ts): numeric bounds stay numbers, a
// bound naming a sibling ("minMeasuredValue to maxMeasuredValue") stays the
// FieldValue reference matter.js resolves at validation time.
function constraintOut(c: any): any {
    if (c === undefined || c.isEmpty) return undefined;
    const o: any = { text: String(c) };
    for (const k of ["none", "desc", "value", "min", "max", "in", "cpMax"]) {
        if (c[k] !== undefined) o[k] = jsonable(c[k]);
    }
    if (c.entry !== undefined) o.entry = constraintOut(c.entry);
    if (c.parts !== undefined) o.parts = c.parts.map(constraintOut);
    return o;
}

// typeOut describes the value type: the stated type name, matter.js's
// metatype, the primitive it encodes as, and — for a named datatype — where
// that datatype lives, so a generator can tell a cluster's own
// ModeOptionStruct from the global "percent".
function typeOut(m: any): any {
    const o: any = {};
    const type = declaredType(m);
    if (type !== undefined) o.type = type;
    const meta = m.effectiveMetatype;
    if (meta !== undefined) o.metatype = meta;
    const prim = m.primitiveBase?.name;
    if (prim !== undefined) o.primitive = prim;
    const base = m.base;
    if (base instanceof DatatypeModel) {
        const owner: any = base.parent;
        // A struct class or an enumeration() of the custom clusters has no
        // parent; it belongs to the cluster that names it.
        if (owner instanceof ClusterModel || (custom && owner === undefined)) o.scope = "cluster";
        else if (owner !== undefined && owner.tag === "matter" && base.children.length) o.scope = "global";
    }
    const entry = m.listEntry;
    if (entry !== undefined) o.entry = valueOut(entry, "member");
    // An anonymous struct ("struct" stated inline, as the AttributeStatus
    // entries of Thermostat's AtomicResponse) defines its fields in place;
    // a named one is described once, under the datatypes.
    if (type === "struct" && meta === "object") o.fields = fieldsOut(m);
    return o;
}

// valueOut is the effective description of an attribute ("element") or of a
// struct, command or event field or list entry ("member"). A member's access
// is its record's — only a fabric-sensitive field ("S") states one of its
// own that matters on the wire — so a member carries just that.
function valueOut(m: any, role: "element" | "member" = "element"): any {
    const o: any = typeOut(m);
    const conformance = conformanceOut(m.effectiveConformance);
    if (conformance !== undefined) o.conformance = conformance;
    const access = accessOut(m.effectiveAccess);
    if (role === "element" && access !== undefined) o.access = access;
    if (role === "member" && access?.fabric !== undefined) o.access = { fabric: access.fabric };
    const quality = qualityOut(m.effectiveQuality);
    if (quality !== undefined) o.quality = quality;
    // isSecret is matter.js's own mark for a key, passcode or network
    // credential whose value its logs redact — not a Matter quality
    // (packages/model/src/elements/ValueElement.ts:53). It is read through
    // ValueModel.effectiveIsSecret (packages/model/src/models/ValueModel.ts:82),
    // the base chain SecretRedaction reads, and carried only when true, so
    // the snapshot grows only where matter.js marks a secret.
    if (m.effectiveIsSecret === true) o.isSecret = true;
    // The effective constraint puts a sibling's own bound in the place of a
    // bound that names it (packages/model/src/logic/ModelTraversal.ts:394-441
    // at 2fc8945be, findConstraint), where the name is the sibling's exactly.
    // It is in the custom clusters, whose members have property names; the
    // element files' ("MinMeasuredValue") never match, and keep the name. What
    // the source states wins here too: "minBrightness to 100", not "1 to 100".
    const constraint = constraintOut(custom ? m.effectiveConstraint.extend(m.constraint) : m.effectiveConstraint);
    if (constraint !== undefined) o.constraint = constraint;
    const def = effectiveDefault(m);
    if (def !== undefined) o.default = def;
    return o;
}

// enumeratedOut describes one value of an enum or one bit (range) of a
// bitmap: its id or bits, its name, and the conformance that gates it on a
// feature ("Warning" of ChangeIndicationEnum needs WRN). Its title is left
// out: the name says it, and nothing reads it. A feature's title stays, which
// the generated definitions carry.
function enumeratedOut(f: any): any {
    const o: any = {};
    const id = f.effectiveId;
    if (id !== undefined) o.id = id;
    o.name = f.name;
    const conformance = conformanceOut(f.effectiveConformance);
    if (conformance !== undefined) o.conformance = conformance;
    const constraint = constraintOut(f.effectiveConstraint);
    if (constraint !== undefined) o.constraint = constraint;
    return o;
}

// fieldsOut lists a struct's, command's, event's, enum's or bitmap's members
// as matter.js's Scope resolves them (base members included), in a stable
// order: by id, a bitmap's by its first bit.
function fieldsOut(m: any): any[] {
    const meta = m.effectiveMetatype;
    const enumerated = meta === "enum" || meta === "bitmap";
    const out: any[] = [];
    for (const f of m.members) {
        if (f.tag !== "field") continue;
        if (enumerated) {
            out.push(enumeratedOut(f));
            continue;
        }
        const o: any = {};
        const id = f.effectiveId;
        if (id !== undefined) o.id = id;
        o.name = f.name;
        Object.assign(o, valueOut(f, "member"));
        out.push(o);
    }
    const order = (o: any) => {
        if (typeof o.id === "number") return o.id;
        const c = o.constraint;
        if (typeof c?.value === "number") return c.value;
        if (typeof c?.min === "number") return c.min;
        return Number.MAX_SAFE_INTEGER;
    };
    out.sort((a, b) => order(a) - order(b) || a.name.localeCompare(b.name));
    return out;
}

function datatypeOut(d: any): any {
    const o: any = { name: d.name, ...typeOut(d) };
    const conformance = conformanceOut(d.effectiveConformance);
    if (conformance !== undefined) o.conformance = conformance;
    // A datatype may carry the mark too (ValueElement.ts:53 is on every
    // value element); as for a value, only when true.
    if (d.effectiveIsSecret === true) o.isSecret = true;
    const constraint = constraintOut(d.effectiveConstraint);
    if (constraint !== undefined) o.constraint = constraint;
    o.fields = fieldsOut(d);
    return o;
}

function eventPriority(e: any): string | undefined {
    const seen = new Set<any>();
    let x = e;
    while (x !== undefined && !seen.has(x)) {
        if (x.priority !== undefined) return x.priority;
        seen.add(x);
        x = x.shadow;
    }
    return undefined;
}

// ---------------------------------------------------------------------------
// Custom clusters.
//
// matterjs-server defines the clusters of its packages/custom-clusters with
// matter.js's decorators, and additions to standard clusters by appending to
// the models. Loading them changes Matter, so this is a run of its own and
// ends the process before anything of parity/schema.json is written.
//
// The bundle is the package's register.ts with the model as an external
// import (script/generate-custom-clusters.sh), the sources its src directory.
// A cluster is a ClusterModel that Matter did not have before, an extension a
// child a standard cluster did not have before. What the source does not state
// stays out: the revision, the access of a command or event and the priority
// of an event would come from matter.js's fallbacks, not from the source.

// excluded are the clusters whose definition the module has from elsewhere.
const excluded = new Map([[0xfff1fc05, "UnitTesting: the id's definition is matter.js's, support/chip-testing"]]);

// statedAccess is the access an element states itself.
function statedAccess(m: any): any {
    return m.access === undefined || String(m.access) === "" ? undefined : accessOut(m.access);
}

function customAttributeOut(a: any): any {
    const effective = valueOut(a);
    delete effective.access;
    const access = statedAccess(a);
    if (access !== undefined) effective.access = access;
    const o: any = { id: a.id, name: a.name, type: effective.type };
    for (const k of ["access", "quality", "constraint"]) {
        // An empty constraint prints as "all".
        if (a[k] !== undefined && !a[k].isEmpty && String(a[k]) !== "") o[k] = String(a[k]);
    }
    return { ...o, effective };
}

function customCommandOut(c: any): any {
    const direction = c.isResponse ? "response" : "request";
    const effective: any = { direction };
    // A request without a response model is answered by a status, as the
    // element files write it for a standard one.
    if (c.isRequest) effective.response = c.responseModel?.name ?? "status";
    const conformance = conformanceOut(c.effectiveConformance);
    if (conformance !== undefined) effective.conformance = conformance;
    const access = statedAccess(c);
    if (access !== undefined) effective.access = access;
    const quality = qualityOut(c.effectiveQuality);
    if (quality !== undefined) effective.quality = quality;
    effective.fields = fieldsOut(c);
    return { id: c.id, name: c.name, direction, effective };
}

function customEventOut(e: any): any {
    const effective: any = {};
    const priority = eventPriority(e);
    if (priority !== undefined) effective.priority = priority;
    const conformance = conformanceOut(e.effectiveConformance);
    if (conformance !== undefined) effective.conformance = conformance;
    const access = statedAccess(e);
    if (access !== undefined) effective.access = access;
    const quality = qualityOut(e.effectiveQuality);
    if (quality !== undefined) effective.quality = quality;
    effective.fields = fieldsOut(e);
    return { id: e.id, name: e.name, effective };
}

// parentless are the datatypes the values name that have no parent: each once,
// by name, as matterjs-server's python generator hoists them
// (generate-python-clusters.ts:735-758 at 9df552b). A payload class is the
// element's own base, not a datatype.
function parentless(cluster: string, values: any[], payloads: any[]): any[] {
    const found = new Map<string, any>();
    const visit = (v: any) => {
        const base = v.operationalBase ?? v.base;
        if (base instanceof DatatypeModel && (base as any).parent === undefined) {
            const known = found.get(base.name);
            if (known === base) return;
            if (known !== undefined) throw new Error(`${cluster}: two datatypes named ${base.name}`);
            found.set(base.name, base);
        }
        if (v.effectiveMetatype === "array" && v.listEntry) visit(v.listEntry);
        if (v.effectiveMetatype === "object") members(v);
    };
    const members = (m: any) => {
        for (const f of m.members) if (f.tag === "field") visit(f);
    };
    values.forEach(visit);
    payloads.forEach(members);
    return [...found.values()];
}

const byID = (a: any, b: any) => a.id - b.id || a.name.localeCompare(b.name);
const byNameOf = (a: any, b: any) => a.name.localeCompare(b.name);

function customClusterOut(model: any): any {
    const isGlobal = (a: any) => a.id >= 0xfff0 && a.id <= 0xffff;
    const attributes = [...model.attributes].filter((a: any) => !isGlobal(a));
    const o: any = { id: model.id, name: model.name };
    // Only a ClusterRevision of its own states a revision; the model's getter
    // answers 1 without one (packages/model/src/models/ClusterModel.ts:154-161
    // at 2fc8945be).
    if ([...model.children].some((c: any) => c.tag === "attribute" && c.id === 0xfffd)) o.revision = model.revision;
    o.attributes = attributes.map(customAttributeOut).sort(byID);
    o.commands = [...model.commands].map(customCommandOut).sort(byID);
    o.events = [...model.events].map(customEventOut).sort(byID);
    o.features = [...model.features]
        .map((f: any) => {
            const bit = f.constraint === undefined ? undefined : Number(`${f.constraint}`);
            if (!Number.isInteger(bit)) throw new Error(`${model.name}: feature ${f.name} states no bit`);
            const effective: any = {};
            if (f.title !== undefined) effective.title = f.title;
            const conformance = conformanceOut(f.effectiveConformance);
            if (conformance !== undefined) effective.conformance = conformance;
            return { name: f.name, bit, effective };
        })
        .sort((a: any, b: any) => a.bit - b.bit);
    o.datatypes = parentless(model.name, attributes, [...model.commands, ...model.events]).map(datatypeOut).sort(byNameOf);
    return o;
}

// placeIn finds the lines of one definition in the sources: from the first
// decorator of the class whose line opens matches, since the revision and the
// features stand in decorators of their own above it, to the next line that end
// matches; what the block begins with is a decorator or the line itself. The definitions come from the
// model; the text is searched for the line numbers alone.
function placeIn(sources: string, dir: string, opens: RegExp, end: RegExp): { path: string; lines: string } {
    const found: { path: string; lines: string }[] = [];
    for (const name of readdirSync(join(sources, dir)).sort()) {
        const text = readFileSync(join(sources, dir, name), "utf8");
        const m = opens.exec(text);
        if (m === null) continue;
        const lines = text.split("\n");
        let first = text.slice(0, m.index).split("\n").length;
        const last = lines.findIndex((line, i) => i >= first && end.test(line));
        for (let i = first - 1; i > 0 && lines[i - 1].trim() !== "" && !lines[i - 1].trimEnd().endsWith("*/"); i--) {
            if (lines[i - 1].startsWith("@")) first = i;
        }
        if (last < 0) throw new Error(`${name}:${first}: no end of the definition`);
        found.push({ path: `packages/custom-clusters/src/${dir}/${name}`, lines: `${first}-${last + 1}` });
    }
    if (found.length !== 1) throw new Error(`${opens}: in ${found.length} files of ${dir}, want one`);
    return found[0];
}

async function customClusters(bundle: string, sources: string): Promise<any> {
    const children = (Matter as any).children;
    const known = new Set<any>(children);
    const before = new Map<any, Set<any>>();
    for (const c of known) if (c instanceof ClusterModel) before.set(c, new Set((c as any).children));
    await import(pathToFileURL(bundle).href);

    const clusters: any[] = [];
    for (const c of children) {
        if (known.has(c)) continue;
        if (!(c instanceof ClusterModel)) throw new Error(`${c.name}: a ${c.tag} beside the clusters`);
        if (excluded.has((c as any).id)) continue;
        const o = customClusterOut(c);
        const at = placeIn(sources, "clusters", new RegExp(`^@cluster\\(0x0*${o.id.toString(16)}\\)`, "im"), /^}$/);
        clusters.push({ ...o, source: at });
    }
    clusters.sort(byID);

    const extensions: any[] = [];
    for (const [c, had] of before) {
        const added = c.children.filter((x: any) => !had.has(x));
        if (!added.length) continue;
        const of = (tag: string) => added.filter((x: any) => x.tag === tag);
        const o: any = {
            id: c.id,
            name: c.name,
            attributes: of("attribute").map(customAttributeOut).sort(byID),
            commands: of("command").map(customCommandOut).sort(byID),
            datatypes: of("datatype").map(datatypeOut).sort(byNameOf),
        };
        if (added.length !== o.attributes.length + o.commands.length + o.datatypes.length) {
            throw new Error(`${c.name}: an addition that is no attribute, command or datatype`);
        }
        const at = placeIn(sources, "extensions", new RegExp(`^clusterExtension\\(\\s*${c.name}\\.id,`, "m"), /^\]?\);$/);
        extensions.push({ ...o, source: at });
    }
    extensions.sort(byID);
    return { matterCommit: out.matter.sourceCommit, clusters, extensions };
}

if (custom) {
    console.log(JSON.stringify(await customClusters(custom.bundle, custom.sources), null, 2));
    process.exit(0);
}

const unmatched: string[] = [];

for (const raw of out.clusters as any[]) {
    const model: any = Matter.get(ClusterModel, raw.id);
    if (model === undefined) {
        unmatched.push(`cluster ${raw.name}`);
        continue;
    }
    if (model.type !== undefined && model.base instanceof ClusterModel) raw.base = model.type;

    const attrs = new Map<number, any>();
    for (const a of model.attributes) if (typeof a.id === "number") attrs.set(a.id, a);
    for (const a of raw.attributes) {
        const m = attrs.get(a.id);
        if (m === undefined) {
            unmatched.push(`${raw.name} attribute ${a.name}`);
            continue;
        }
        a.effective = valueOut(m);
    }

    const cmds = new Map<string, any>();
    for (const c of model.commands) cmds.set(`${c.id}:${c.effectiveDirection}`, c);
    for (const c of raw.commands) {
        const direction = c.direction ?? (c.name.endsWith("Response") ? "response" : "request");
        const m = cmds.get(`${c.id}:${direction}`);
        if (m === undefined) {
            unmatched.push(`${raw.name} command ${c.name}`);
            continue;
        }
        const e: any = {};
        if (m.effectiveDirection !== undefined) e.direction = m.effectiveDirection;
        if (m.effectiveResponse !== undefined) e.response = m.effectiveResponse;
        const conformance = conformanceOut(m.effectiveConformance);
        if (conformance !== undefined) e.conformance = conformance;
        const access = accessOut(m.effectiveAccess);
        if (access !== undefined) e.access = access;
        // The command's qualities — largeMessage ("L") is the one matter.js
        // reads from a command (ClientInteraction.ts inferLargeMessage).
        const quality = qualityOut(m.effectiveQuality);
        if (quality !== undefined) e.quality = quality;
        e.fields = fieldsOut(m);
        c.effective = e;
    }

    const evts = new Map<number, any>();
    for (const e of model.events) if (typeof e.id === "number") evts.set(e.id, e);
    for (const ev of raw.events) {
        const m = evts.get(ev.id);
        if (m === undefined) {
            unmatched.push(`${raw.name} event ${ev.name}`);
            continue;
        }
        const e: any = {};
        const priority = eventPriority(m);
        if (priority !== undefined) e.priority = priority;
        const conformance = conformanceOut(m.effectiveConformance);
        if (conformance !== undefined) e.conformance = conformance;
        const access = accessOut(m.effectiveAccess);
        if (access !== undefined) e.access = access;
        const quality = qualityOut(m.effectiveQuality);
        if (quality !== undefined) e.quality = quality;
        e.fields = fieldsOut(m);
        ev.effective = e;
    }

    const feats = new Map<string, any>();
    for (const f of model.features) feats.set(f.name, f);
    for (const f of raw.features ?? []) {
        const m = feats.get(f.name);
        if (m === undefined) {
            unmatched.push(`${raw.name} feature ${f.name}`);
            continue;
        }
        const e: any = {};
        if (m.title !== undefined) e.title = m.title;
        const conformance = conformanceOut(m.effectiveConformance);
        if (conformance !== undefined) e.conformance = conformance;
        f.effective = e;
    }

    // A derived cluster's own FeatureMap replaces the base's in the raw
    // layer, so a feature it inherits without restating (TemperatureAlarm's
    // RESET from Alarm Base) is missing from the loop above. The operational
    // model has it — ClusterModel.features visits the FeatureMap's
    // inheritance — so emit it from there, in bit order.
    const rawFeatures = new Set((raw.features ?? []).map((f: any) => f.name));
    let inherited = false;
    for (const m of model.features) {
        if (rawFeatures.has(m.name)) continue;
        const bit = m.constraint === undefined ? undefined : Number(`${m.constraint}`);
        const f: any = {
            name: m.name,
            conformance: m.conformance === undefined ? undefined : `${m.conformance}`,
            description: m.description,
            bit: Number.isInteger(bit) ? bit : undefined,
        };
        const e: any = {};
        if (m.title !== undefined) e.title = m.title;
        const conformance = conformanceOut(m.effectiveConformance);
        if (conformance !== undefined) e.conformance = conformance;
        f.effective = e;
        (raw.features ??= []).push(f);
        inherited = true;
    }
    if (inherited) raw.features.sort((a: any, b: any) => (a.bit ?? 0) - (b.bit ?? 0));

    const datatypes: any[] = [];
    for (const d of model.datatypes) datatypes.push(datatypeOut(d));
    datatypes.sort((a, b) => a.name.localeCompare(b.name));
    raw.datatypes = datatypes;
}

// The global datatypes that carry members (the structs, enums and bitmaps
// clusters reference by name, such as the semantic tag struct); the global
// scalars ("percent", "epoch-s", …) are described where they are used.
const globalDatatypes: any[] = [];
for (const d of (Matter as any).children) {
    if (d.tag !== "datatype" || !d.children.length) continue;
    globalDatatypes.push(datatypeOut(d));
}
globalDatatypes.sort((a, b) => a.name.localeCompare(b.name));
(out as any).globalDatatypes = globalDatatypes;

// ---------------------------------------------------------------------------
// Device-type layer.
//
// What matter.js's device type validation reads
// (packages/model/src/logic/device-types/DeviceTypeConformance.ts, driven by
// packages/node/src/node/server/DeviceTypeConformanceService.ts): each
// device type's own requirement tree as the operational model holds it
// (DeviceTypeModel.requirements — server and client clusters with their
// nested feature / attribute / command / event requirements, component
// device types, condition requirements), the conditions it declares, how
// it composes its PartsList (effectiveComposition) and the device type it
// derives from, plus the Base device type, whose requirements and
// conditions apply to every endpoint. Each requirement carries what
// RequirementResolver resolves it to, so the Go side judges the same
// referent matter.js judges. Appended as new keys only: every key above
// keeps its content and position.
//
// Each cluster also gains its effective classification and, where a
// binding never directs it, bindable: false — the inputs of Base's Server
// and Client conditions (ResolvedEndpoint.hasApplicationServer /
// hasBindableApplicationClient).

for (const raw of out.clusters as any[]) {
    const model: any = Matter.get(ClusterModel, raw.id);
    const classification = model?.effectiveClassification;
    if (classification !== undefined) raw.classification = classification;
    if (model !== undefined && model.effectiveBindable === false) raw.bindable = false;
}

// ---------------------------------------------------------------------------
// Order layer.
//
// Each cluster's "attributeOrder" is the list of its attribute ids in the
// order matter.js walks them when a server answers a wildcard read: the
// order matter.js's own Scope(model).membersOf(model, …) yields for the
// cluster's model (packages/model/src/logic/Scope.ts:167-200 at db021da0).
// A server builds its attribute list by iterating exactly that function
// (clusterTypeProtocolOf, packages/node/src/node/integration/
// ProtocolService.ts:449-522, through RootSupervisor.membersOf, whose
// default conformance mode is "deconflicted", RootSupervisor.ts:226-231),
// and the read response walks that list as it stands
// (packages/protocol/src/action/server/AttributeReadResponse.ts:378-380).
// The result is the cluster's own members, inherited ones after a derived
// cluster's own (findAllMembers, Scope.ts:287-333), then the global
// attributes the cluster does not define, appended in Scope.ts's GLOBAL_IDS
// order (:18; injectGlobalAttributes, :339-358). It is not ascending: LevelControl
// lists Options (0x000F) after OnLevel … DefaultMoveRate (0x0010-0x0014).
// The list's order is its meaning; the attributes array above stays sorted
// by id. A server whose schema differs from the cluster's model (a device
// type's .alter(), a server's schema.extend) walks its own schema instead —
// that is not the model, and not here.
//
// "globalAttributeOrder" is the same function's answer for a cluster model
// that defines no attribute of its own — what a host's own cluster starts
// from: the global attributes in the order injectGlobalAttributes appends
// them. It is computed on a throwaway cluster under a throwaway root that
// holds copies of the global attributes, so Matter itself is not touched.
const unordered: string[] = [];
const attributeOrderOf = (model: any): number[] => {
    const tags = [ElementTag.Attribute];
    const scope = Scope(model);
    const ids = [...scope.membersOf(model, { tags, conformance: "deconflicted" })].map((m: any) => m.id);
    // "deconflicted" keeps one member per name, the one the scope's feature
    // selection makes applicable; the snapshot carries no feature selection,
    // so the order is emitted only where it does not depend on one.
    const all = [...scope.membersOf(model, { tags, conformance: "ignore" })].map((m: any) => m.id);
    if (ids.join() !== all.join()) {
        unordered.push(`${model.name}: the member order depends on the feature selection`);
    }
    return ids;
};
const globalAttributeIds = new Set<number>();
for (const c of (Matter as any).children) if (c.tag === "attribute" && typeof c.id === "number") globalAttributeIds.add(c.id);
for (const raw of out.clusters as any[]) {
    const model: any = Matter.get(ClusterModel, raw.id);
    if (model === undefined) continue; // reported by the resolved layer
    const order = attributeOrderOf(model);
    const listed = new Set(order);
    if (listed.size !== order.length) unordered.push(`${raw.name}: an attribute id twice in the member order`);
    for (const a of raw.attributes) {
        if (!listed.has(a.id)) unordered.push(`${raw.name}: attribute ${a.name} missing from the member order`);
    }
    const own = new Set(raw.attributes.map((a: any) => a.id));
    for (const id of order) {
        if (!own.has(id) && !globalAttributeIds.has(id)) unordered.push(`${raw.name}: member ${id} neither the cluster's nor global`);
    }
    raw.attributeOrder = order;
}
const globalAttributeOrder = (() => {
    const empty = new ClusterModel({ name: "GoFabricEmptyCluster" });
    new MatterModel({
        name: "GoFabricOrderRoot",
        children: [...(Matter as any).children.filter((c: any) => c.tag === "attribute").map((c: any) => c.clone()), empty],
    } as any);
    return attributeOrderOf(empty);
})();
if (unordered.length) {
    console.error("attribute order:\n  " + unordered.join("\n  "));
    process.exit(1);
}

// referentOut is what RequirementResolver resolves a requirement to: the
// cluster, the feature (by code), the attribute / command / event (by
// name, of the stated kind), the command field, the component device type
// or the asserted condition. Absent when it resolves to nothing, which
// matter.js leaves unjudged. A feature, attribute, command or event whose
// own conformance is provisional is marked: matter.js never reports one
// missing (DeviceTypeConformance.ts isProvisional).
function referentOut(r: any): any {
    const provisional = (m: any) => m instanceof ValueModel && m.conformance.isProvisional;
    switch (r.element) {
        case "serverCluster":
        case "clientCluster": {
            const c = RequirementResolver.clusterOf(r);
            return c?.id === undefined ? undefined : { id: c.id, name: c.name };
        }
        case "feature": {
            const f: any = RequirementResolver.featureOf(r);
            if (f === undefined) return undefined;
            const o: any = { name: f.name };
            const bit = f.constraint === undefined ? undefined : Number(`${f.constraint}`);
            if (Number.isInteger(bit)) o.bit = bit;
            if (provisional(f)) o.provisional = true;
            return o;
        }
        case "attribute":
        case "command":
        case "event": {
            const e: any = RequirementResolver.elementOf(r);
            if (e === undefined) return undefined;
            const o: any = { name: e.name };
            if (typeof e.id === "number") o.id = e.id;
            if (provisional(e)) o.provisional = true;
            return o;
        }
        case "commandField": {
            const f: any = RequirementResolver.commandFieldOf(r);
            if (f === undefined) return undefined;
            const o: any = { command: f.parent?.name, name: f.name };
            if (typeof f.id === "number") o.id = f.id;
            return o;
        }
        case "deviceType": {
            const d: any = RequirementResolver.deviceTypeOf(r);
            return d === undefined ? undefined : { id: d.id, name: d.name };
        }
        case "condition": {
            const c: any = RequirementResolver.conditionOf(r);
            return c === undefined ? undefined : { declarer: c.parent?.name, name: c.name };
        }
    }
    return undefined;
}

// requirementOut is one requirement, its aspects as matter.js parses them
// (conformance as its AST, constraint, quality, access), the referent it
// resolves to and its nested requirements, in declaration order — the
// order matter.js judges and reports them in.
function requirementOut(r: any): any {
    const o: any = { element: r.element, name: r.name };
    if (typeof r.id === "number") o.id = r.id;
    if (r.type !== undefined) o.type = r.type;
    if (r.instanceNumber !== undefined) o.instance = r.instanceNumber;
    if (r.location !== undefined) o.location = r.location;
    const conformance = conformanceOut(r.conformance);
    if (conformance !== undefined) o.conformance = conformance;
    const constraint = constraintOut(r.constraint);
    if (constraint !== undefined) o.constraint = constraint;
    const quality = qualityOut(r.quality);
    if (quality !== undefined) o.quality = quality;
    const access = accessOut(r.access);
    if (access !== undefined) o.access = access;
    if (r.default !== undefined) o.default = jsonable(r.default);
    const referent = referentOut(r);
    if (referent !== undefined) o.referent = referent;
    const nested = r.requirements.map(requirementOut);
    if (nested.length) o.requirements = nested;
    return o;
}

function deviceTypeEffective(m: any): any {
    const o: any = { composition: m.effectiveComposition };
    if (m.type !== undefined && m.base instanceof DeviceTypeModel) o.base = m.type;
    o.conditions = m.all(ConditionModel).map((c: any) => c.name);
    o.requirements = m.requirements.map(requirementOut);
    return o;
}

for (const raw of out.deviceTypes as any[]) {
    const model: any = Matter.get(DeviceTypeModel, raw.id);
    if (model === undefined) {
        unmatched.push(`device type ${raw.name}`);
        continue;
    }
    raw.effective = deviceTypeEffective(model);
}

// The Base device type has no id, so the loop above never emits it; its
// requirements hold for an endpoint whatever device type it has
// (DeviceTypeConformance.check, lookupsFor(model).baseDeviceTypes).
const baseDeviceTypes: any[] = [];
for (const m of (Matter as any).deviceTypes as any[]) {
    if (m.classification !== "base") continue;
    baseDeviceTypes.push({
        name: m.name,
        classification: m.classification,
        revision: m.revision,
        effective: deviceTypeEffective(m),
    });
}
baseDeviceTypes.sort((a, b) => a.name.localeCompare(b.name));
(out as any).baseDeviceTypes = baseDeviceTypes;

if (unmatched.length) {
    // A raw element the operational model does not know means the two layers
    // disagree about the cluster's shape; refuse to emit a snapshot that
    // would describe it twice, differently.
    console.error("elements without an operational model:\n  " + unmatched.join("\n  "));
    process.exit(1);
}

// The definition-only clusters: a cluster element without an id that only
// declares datatypes other clusters reference by "Owner.Name" — at the pin
// WebRtcTransportDefinitions (web-rtc-transport-definitions.element.ts:12-76),
// whose WebRTCSessionStruct, ICECandidateStruct and ICEServerStruct the
// WebRTC transport provider and requestor carry. matter.js's model resolves
// such a reference into the owner's datatype as for any cluster, so the
// snapshot lists each one's datatypes, as a cluster's "datatypes". An
// id-less base (AlarmBase, ModeBase, …) is not one: its derivations carry
// its datatypes already. Appended as a new key: every key above keeps its
// content and position.
const bases = new Set((out.clusters as any[]).map(raw => raw.base).filter(b => b !== undefined));
const definitions: any[] = [];
for (const c of (Matter as any).children) {
    if (c.tag !== "cluster" || c.id !== undefined || bases.has(c.name)) continue;
    const datatypes: any[] = [];
    for (const d of c.datatypes) datatypes.push(datatypeOut(d));
    datatypes.sort((a, b) => a.name.localeCompare(b.name));
    definitions.push({ name: c.name, datatypes });
}
definitions.sort((a, b) => a.name.localeCompare(b.name));
(out as any).definitions = definitions;

// Appended last, after every key above (the order layer).
(out as any).globalAttributeOrder = globalAttributeOrder;

console.log(JSON.stringify(out, null, 2));

// The import above is a bare `@matter/model` specifier, so node has to resolve
// it from inside the matter.js checkout — copy this file in rather than running
// it in place, and build packages/model first (`npm run build`). Writing stdout
// straight over parity/schema.json would truncate the embed if the extractor
// throws — or refuses: it exits 1 without a snapshot when the checkout has no
// HEAD to record or differs from it (sourceCommit above) — so land it in a
// temporary file and move it into place only on a zero exit status:
//
//   cd ../matter.js
//   cp <go-fabric>/script/extract-from-matter-js.ts .gofabric-extract.mts
//   node .gofabric-extract.mts > /tmp/schema.json && \
//       mv /tmp/schema.json <go-fabric>/parity/schema.json
//   rm .gofabric-extract.mts
//
// Then regenerate everything that reads it — the schema tables, the cluster
// definitions and the device types (go generate ./schema/... runs only the
// first, and cluster/spec and device/ would stay stale):
//
//   cd <go-fabric> && go run ./script/generate_matter_schema.go && \
//       gofumpt -w schema/ && go run ./script/clustergen && go run ./script/devicegen
//
// make generate-matter-schema does all of it — the build, the extract, the
// move and the three generators.
