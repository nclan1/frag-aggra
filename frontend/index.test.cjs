const { test } = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const vm = require("node:vm");

// Minimal DOM for exercising the shipped page's fetch-to-render contract in Node.
class Element {
    children = [];
    attributes = {};
    dataset = {};
    text = "";
    set textContent(value) { this.text = String(value); this.children = []; }
    get textContent() { return this.text + this.children.map(child => child.textContent).join(""); }
    append(...children) { this.children.push(...children); }
    replaceChildren(...children) { this.text = ""; this.children = children; }
    setAttribute(name, value) { this.attributes[name] = value; }
    addEventListener() {}
}

test("listings show USD per mL using actual remaining volume, without guessing missing values", async () => {
    const cases = [
        ["$120", "100ml", "$1.20 / mL"],
        ["$120", "80/100ml", "$1.50 / mL"],
        ["$17", "7.5ml", "$2.27 / mL"],
        [" $ 1,200.50 ", " 50 / 100 ML ", "$24.01 / mL"],
        ["$0", "10ml", "$0.00 / mL"],
        ["$0.01", "100ml", "<$0.01 / mL"],
        ["See Spreadsheet", "10ml", "— / mL"],
        ["", "10ml", "— / mL"],
        [null, "10ml", "— / mL"],
        ["$25", "", "— / mL"],
        ["$25", "0ml", "— / mL"],
        ["$25", "0/100ml", "— / mL"],
        ["$25", "110/100ml", "— / mL"],
        ["$25", "10/0ml", "— / mL"],
        ["$25", "10-20ml", "— / mL"],
        ["$25", "10ml + 5ml", "— / mL"],
        ["$25", "3.4oz", "— / mL"],
        ["$25", "about 10ml", "— / mL"],
        ["$-25", "10ml", "— / mL"],
        ["€25", "10ml", "— / mL"],
        ["$20-25", "10ml", "— / mL"],
        ["$1,2", "10ml", "— / mL"],
        ["0x20", "10ml", "— / mL"],
    ];
    const nodes = new Map();
    const document = {
        documentElement: new Element(),
        getElementById(id) {
            if (!nodes.has(id)) nodes.set(id, new Element());
            return nodes.get(id);
        },
        createElement: () => new Element(),
        querySelectorAll: () => [],
    };
    const html = readFileSync(`${__dirname}/index.html`, "utf8");
    const script = [...html.matchAll(/<script>([\s\S]*?)<\/script>/g)].at(-1)[1];
    vm.runInNewContext(script, {
        document, URL, URLSearchParams, AbortController,
        fetch: async () => ({
            ok: true,
            json: async () => ({
                data: cases.map(([price, size], i) => ({ name: `Offer ${i}`, price, size })),
                meta: { total_count: cases.length },
            }),
        }),
    });
    await new Promise(resolve => setImmediate(resolve));
    const rows = nodes.get("listings-grid").children;
    assert.equal(rows.length, cases.length);
    rows.forEach((row, i) => {
        const unit = row.children[2].children[0];
        assert.equal(unit.textContent, cases[i][2], `price=${cases[i][0]}, size=${cases[i][1]}`);
        if (cases[i][2] === "— / mL") assert.equal(unit.attributes["aria-label"], "Price per mL unavailable");
    });
    assert.equal(rows[0].children[2].text, "$120");
    assert.equal(rows[6].children[2].text, "See post for price");
    assert.equal(nodes.get("results").attributes["aria-busy"], "false");
});
