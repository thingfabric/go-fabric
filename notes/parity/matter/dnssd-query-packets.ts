// Prints, as JSON, the query packets matter.js sends after one received
// packet that both makes a resolving service change and names an instance
// somebody asks for: DnssdNames, QueryMulticaster, IpService and
// IpServiceResolution (packages/general/src/net/dns-sd/) on Node's own
// timers, with a socket that records what is sent. An observer of
// `discovered` stands for the commissionable scanner, which asks for the
// SRV and TXT of a PTR's target. Each record order runs REPEAT times (40);
// the output holds each distinct outcome once with its count.
//
// client/discovery:TestParityDiscovery_OneQueryPerResponse holds the module
// to the outcome.
//
// Run command (Node runs the TypeScript itself; the packages need a build of
// the commit in question, see README.md):
//   MATTERJS_DIR=../matter.js node notes/parity/matter/dnssd-query-packets.ts
// A build of one commit without touching the checkout, in an empty $DIR:
//   git -C ../matter.js archive effbe2151 packages/general | tar -x -C $DIR
//   cd $DIR/packages/general && esbuild $(find src -name '*.ts') --outdir=dist/cjs \
//       --outbase=src --format=cjs --platform=node
//   echo '{"type":"commonjs","imports":{"#*":"./*"}}' > dist/cjs/package.json
//   and link packages/general as $DIR/node_modules/@matter/general, @noble
//   beside it; then MATTERJS_DIR=$DIR.

const path = require("path");

const matterJsRoot = process.env.MATTERJS_DIR ?? path.resolve(__dirname, "../../../../matter.js");
const general = require(path.join(matterJsRoot, "node_modules/@matter/general/dist/cjs/index.js"));
const { Abort, DnsMessageType, DnsRecordClass, DnsRecordType, DnssdNames, IpService, IpServiceResolution, Observable } =
    general;

const repeat = Number(process.env.REPEAT ?? 40);
const wait = (ms: number) => new Promise(resolve => setTimeout(resolve, ms));

const service = "service._matter._tcp.local";
const type = "_matterc._udp.local";
const instance = `instance.${type}`;
const record = (name: string, recordType: number, value: unknown) => ({
    name,
    recordType,
    value,
    recordClass: DnsRecordClass.IN,
    ttl: 120_000,
    flushCache: false,
});
const records = {
    SRV: record(service, DnsRecordType.SRV, { priority: 0, weight: 0, port: 5540, target: "host.local" }),
    TXT: record(service, DnsRecordType.TXT, [new TextEncoder().encode("SII=500")]),
    PTR: record(type, DnsRecordType.PTR, instance),
};
const orders = [
    ["SRV", "TXT", "PTR"],
    ["PTR", "SRV", "TXT"],
    ["TXT", "SRV", "PTR"],
] as const;

async function packets(order: readonly (keyof typeof records)[]) {
    const sent: string[][] = [];
    const receipt = new Observable();
    const socket = new Proxy(
        {
            receipt,
            send: async (message: any) => {
                sent.push(message.queries.map((q: any) => `${q.name.split(".")[0]} ${DnsRecordType[q.recordType]}`));
            },
        } as any,
        { get: (target, key) => (key in target ? target[key] : () => {}) },
    );
    const names = new DnssdNames({ socket, entropy: { randomUint32: 0 }, filter: () => true });
    names.discovered.on((name: any) => {
        if (name.qname === type) {
            names.solicitor.solicit({
                name: names.get(instance),
                recordTypes: [DnsRecordType.SRV, DnsRecordType.TXT],
            });
        }
    });
    const abort = new Abort();
    void IpServiceResolution(new IpService(service, "", names), abort).catch(() => {});
    await wait(30); // the resolution's own first query is out
    sent.length = 0;
    receipt.emit({
        messageType: DnsMessageType.Response,
        transactionId: 0,
        queries: [],
        answers: order.map(key => records[key]),
        authorities: [],
        additionalRecords: [],
        sourceIntf: "test",
    });
    await wait(40);
    const result = sent.slice();
    abort();
    return result;
}

(async () => {
    const out = [];
    for (const order of orders) {
        const outcomes = new Map<string, number>();
        for (let i = 0; i < repeat; i++) {
            const key = JSON.stringify(await packets(order));
            outcomes.set(key, (outcomes.get(key) ?? 0) + 1);
        }
        out.push({ records: order, outcomes: [...outcomes].map(([p, count]) => ({ count, packets: JSON.parse(p) })) });
    }
    console.log(JSON.stringify(out, null, 1));
    process.exit(0);
})();
