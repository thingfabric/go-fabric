// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

package main

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

// outlineRows writes an outline as "kind container.name lo-hi", in order.
func outlineRows(file, src string) []string {
	decls := outlineOf(file, strings.Split(src, "\n"))
	out := make([]string, 0, len(decls))
	for _, d := range decls {
		name := d.Name
		if d.In != "" {
			name = d.In + "." + name
		}
		out = append(out, fmt.Sprintf("%s %s %d-%d", d.Kind, name, d.Lo, d.Hi))
	}
	return out
}

func wantRows(t *testing.T, file, src string, want []string) {
	t.Helper()
	got := outlineRows(file, src)
	if !slices.Equal(got, want) {
		t.Errorf("outline of %s:\n got  %s\n want %s", file, strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

func TestOutlineTypeScript(t *testing.T) {
	t.Parallel()
	const src = `import { A, B } from "#x";
const logger = Logger.get("}{");

/** Doc of the class. */
export class CaseServer implements ProtocolHandler {
    readonly id = CASE;
    #sessions: SessionManager;
    #tables = new Map<string, { a: number }>();

    constructor(sessions: SessionManager) {
        this.#sessions = sessions;
    }

    get requiresSecureSession() {
        return false;
    }

    async onNewExchange(exchange: MessageExchange): Promise<{ a: number }> {
        try {
            // it's a brace }
            await this.#handle(` + "`${exchange.id}{`" + `);
        } catch (error) {
            const cause = asError(error);
            throw /[}"]/.exec(cause);
        }
    }

    // The next one
    async #resume(
        cx: Context,
    ) {
        return true;
    }
}

export namespace CaseServer {
    export interface Options {
        limit?: number;
        run(): void;
    }
    export const MAX = 3;
}

export type Pair =
    | { kind: "a" }
    | { kind: "b" };

export enum Mode {
    One = 1,
    Two,
}

export function helper(a: string): a is "x" {
    function inner() {
        return 1;
    }
    return inner() === 1;
}

const arrow = async (x: number) => {
    return x;
};
`
	wantRows(t, "CaseServer"+ts, src, []string{
		"const logger 2-2",
		"class CaseServer 5-34",
		"field CaseServer.id 6-6",
		"field CaseServer.#sessions 7-7",
		"field CaseServer.#tables 8-8",
		"method CaseServer.constructor 10-12",
		"method CaseServer.requiresSecureSession 14-16",
		"method CaseServer.onNewExchange 18-26",
		"const onNewExchange.cause 23-23",
		"method CaseServer.#resume 29-33",
		"namespace CaseServer 36-42",
		"interface CaseServer.Options 37-40",
		"field Options.limit 38-38",
		"method Options.run 39-39",
		"const CaseServer.MAX 41-41",
		"type Pair 44-46",
		"enum Mode 48-51",
		"member Mode.One 49-49",
		"member Mode.Two 50-50",
		"function helper 53-58",
		"function helper.inner 54-56",
		"const arrow 60-62",
	})
	decls := outlineOf("CaseServer"+ts, strings.Split(src, "\n"))
	for name, doc := range map[string]int{"CaseServer": 4, "#resume": 28, "onNewExchange": 18} {
		i := slices.IndexFunc(decls, func(d decl) bool { return d.Name == name })
		if decls[i].Doc != doc {
			t.Errorf("%s: doc starts at %d, want %d", name, decls[i].Doc, doc)
		}
	}
}

func TestOutlineTypeScriptTests(t *testing.T) {
	t.Parallel()
	wantRows(t, "XTest"+ts, `describe("CASE sessions", () => {
    const site = new Site();

    before(async () => {
        await site.init();
    });

    describe("with 'quotes'", () => {
        it("replaces the CATs of a rejected resumption", async () => {
            expect(1).equal(1);
        });

        it(
            "breaks its title",
            async () => {},
        );
    });

    for (const x of [1, 2]) {
        it.only(`+"`case ${x}`"+`, () => {
            run(x);
        });
    }
});
`, []string{
		"test CASE sessions 1-24",
		"const CASE sessions.site 2-2",
		"call CASE sessions.before 4-6",
		"test CASE sessions.with 'quotes' 8-17",
		"test with 'quotes'.replaces the CATs of a rejected resumption 9-11",
		"test with 'quotes'.breaks its title 13-16",
		"test CASE sessions.case ${x} 20-22",
	})
}

func TestOutlineSchemaElement(t *testing.T) {
	t.Parallel()
	wantRows(t, "x.element"+ts, `export const Identify = Cluster(
    { name: "Identify", id: 0x3 },
    Attribute({ name: "IdentifyTime", id: 0x0, type: "uint16" }),
    Command(
        { name: "TriggerEffect", id: 0x40 },
        Field({ name: "EffectIdentifier", id: 0x0 })
    )
);
`, []string{
		"const Identify 1-8",
		"element Identify 1-8",
		"element IdentifyTime 3-3",
		"element TriggerEffect 4-7",
		"element EffectIdentifier 6-6",
	})
}

func TestOutlineCpp(t *testing.T) {
	t.Parallel()
	const src = `#include <x.h>
#define SIMPLE 1
#define LONG(a) \
    do_it(a);   \
    more(a)

namespace chip {
namespace {
constexpr uint32_t kSpake2p_Min = 1000;

bool IsLower(char c)
{
    return c == '}';
}
} // namespace

using namespace Crypto;

class DLL_EXPORT Server : public Base, private Other
{
public:
    Server() : mA(1), mB{ 2 } {}
    ~Server() override;
    static CHIP_ERROR Init(const Params & params,
                           int n);
    bool operator==(const Server & other) const { return true; }

private:
    enum : uint8_t { kNone = 0 };
    struct Entry
    {
        int id = 0;
    };
    Entry mEntry;
};

enum class Mode : uint8_t
{
    kOne = 1,
};

CHIP_ERROR Server::Init(const Params & params, int n)
{
    VerifyOrReturnError(n > 0, CHIP_ERROR_INVALID_ARGUMENT);
#if CONFIG
    if (n > 1)
    {
#else
    if (n > 2)
    {
#endif
        mA = n;
    }
    return CHIP_NO_ERROR;
}

template <typename T>
std::optional<T> Spake2p<T>::Compute(T a) const
{
    return a;
}

TEST_F(TestServer, TestInit)
{
    EXPECT_TRUE(true);
}
} // namespace chip
`
	wantRows(t, "Server"+".cpp", src, []string{
		"macro SIMPLE 2-2",
		"macro LONG 3-5",
		"namespace chip 7-67",
		"const chip.kSpake2p_Min 9-9",
		"function chip.IsLower 11-14",
		"class chip.Server 19-35",
		"method Server.Server 22-22",
		"method Server.~Server 23-23",
		"method Server.Init 24-25",
		"method Server.operator== 26-26",
		"member Server.kNone 29-29",
		"class Server.Entry 30-33",
		"field Entry.id 32-32",
		"field Server.mEntry 34-34",
		"enum chip.Mode 37-40",
		"member Mode.kOne 39-39",
		"method Server.Init 42-55",
		"method Spake2p.Compute 57-61",
		"test TestServer.TestInit 63-66",
	})
}

func TestOutlinePython(t *testing.T) {
	t.Parallel()
	wantRows(t, "TC_ACE_1_2"+".py", `import x

LIMIT = 3


class TC_ACE_1_2(MatterBaseTest):
    timeout = 5

    @async_test_body
    async def test_TC_ACE_1_2(self):
        self.step(1)
        a = "def no():"
        self.step("2a")
        await self.go(
            a)

    def steps_TC_ACE_1_2(self):
        return [
            TestStep(1, "Commissioning, already done",
                     is_commissioning=True),
            TestStep("2a", "TH1 writes"),
        ]


def main():
    pass
`, []string{
		"const LIMIT 3-3",
		"class TC_ACE_1_2 6-22",
		"const TC_ACE_1_2.timeout 7-7",
		"method TC_ACE_1_2.test_TC_ACE_1_2 9-15",
		"step test_TC_ACE_1_2.step 1 11-12",
		"step test_TC_ACE_1_2.step 2a 13-15",
		"method TC_ACE_1_2.steps_TC_ACE_1_2 17-22",
		"test steps_TC_ACE_1_2.Commissioning, already done 19-20",
		"test steps_TC_ACE_1_2.TH1 writes 21-21",
		"function main 25-26",
	})
}

func TestOutlineYAML(t *testing.T) {
	t.Parallel()
	wantRows(t, "Test_TC_OO_2_1"+".yaml", `name: 4.2.1. [TC-OO-2.1] Attributes

config:
    nodeId: 0x12344321

tests:
    - label: "Step 1: Commission DUT"
      cluster: "DelayCommands"
      arguments:
          values:
              - name: "nodeId"

    # comment
    - label:
          "Step 2: TH reads
          the attribute"
      command: "readAttribute"
`, []string{
		"key name 1-1",
		"key config 3-4",
		"key tests 6-17",
		"test Step 1: Commission DUT 7-11",
		"test Step 2: TH reads the attribute 14-17",
	})
}
