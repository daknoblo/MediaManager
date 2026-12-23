const {test} = require("node:test");
const assert = require("node:assert/strict");
const {spawnSync} = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");

const script = path.join(__dirname, "check-no-histories.sh");

function check(files) {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "histories-"));
  try {
    assert.equal(spawnSync("git", ["init", "-q"], {cwd: dir}).status, 0);
    for (const [name, content] of Object.entries(files)) fs.writeFileSync(path.join(dir, name), content);
    return spawnSync("bash", [script], {cwd: dir}).status;
  } finally {
    fs.rmSync(dir, {recursive: true, force: true});
  }
}

const table = 'Title,Date\n"An invented title","03.12.2024"\n';

test("viewing histories are rejected, whatever they are called", () => {
  assert.equal(check({"history.CSV": table}), 1);
  assert.equal(check({"with space.txt": "\ufeff" + table}), 1);
  assert.equal(check({"wide.txt": Buffer.from("\ufeff" + table, "utf16le")}), 1);
  assert.equal(check({"copy.md": "Profile Name,Start Time,Duration,Title\n"}), 1);
  assert.equal(check({"NetflixViewingHistory.bak": "x"}), 1);
});

test("source code that mentions the format is fine", () => {
  assert.equal(check({"a_test.go": `package a\n\nconst file = "Title,Date\\n"\n`, "notes.md": "# Title\n\nDate\n"}), 0);
});
