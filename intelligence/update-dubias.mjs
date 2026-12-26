import fs from 'node:fs';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { fileURLToPath } from 'node:url';

// Export code, data and fixtures from one immutable commit. This script never
// follows the clone's working files, so mixed revisions cannot enter a build.
const root = path.dirname(fileURLToPath(import.meta.url));
const [repo, revision] = process.argv.slice(2);
if (!repo || !revision) throw new Error('Usage: node update-dubias.mjs REPO COMMIT');
const git = args => execFileSync('git', ['-C', repo, ...args], { maxBuffer: 64 * 1024 * 1024 });
const commit = git(['rev-parse', `${revision}^{commit}`]).toString().trim();
const timestamp = new Date(git(['show', '-s', '--format=%cI', commit]).toString().trim()).toISOString().slice(0, 19).replace(/[-T:]/g, '');
const read = source => git(['show', `${commit}:${source}`]);
const write = (target, data) => {
  const resolved = path.resolve(root, target);
  if (!resolved.startsWith(root + path.sep)) throw new Error('Invalid export path');
  fs.mkdirSync(path.dirname(resolved), { recursive: true });
  fs.writeFileSync(resolved, data);
};
const files = git(['ls-tree', '-r', '--name-only', commit, 'sdk/go']).toString().trim().split('\n');
for (const source of files) write('third_party/dubias/' + source.slice('sdk/go/'.length), read(source));
write('third_party/dubias/LICENSE', read('LICENSE'));
write('third_party/dubias/UPSTREAM.md', `# Official Dubias Go SDK\n\nSource: https://github.com/Ikaleio/dubias/tree/${commit}/sdk/go\n\nCommit: ${commit}\n\nUnchanged Git export of sdk/go plus its MIT license. Sub2API transport stays outside this module.\n`);
const modulePath = path.join(root, 'go.mod');
const moduleText = fs.readFileSync(modulePath, 'utf8');
write('go.mod', moduleText.replace(/(require github\.com\/Ikaleio\/dubias\/sdk\/go )\S+/, `$1v0.0.0-${timestamp}-${commit.slice(0, 12)}`));

const data = 'internal/candyeval/data/lm-detector/';
const bank = JSON.parse(read('data/unified_bank.json'));
const models = bank.models.map(({ id, display_name, family, family_name, response_count }) => ({ id, display_name, family, family_name, response_count }));
write(data + 'models.json', JSON.stringify({ built_at: bank.built_at, revision: commit, models }, null, 2) + '\n');
write(data + 'shared_detector.bin', read('data/shared_detector.bin'));
write(data + 'LICENSE', read('LICENSE'));
for (const [source, target] of [['analyze', 'golden'], ['parse', 'parse'], ['requests', 'requests']]) {
  write(`internal/candyeval/testdata/lm-detector-${target}.json`, read(`sdk/conformance/${source}.json`));
}
console.log(`Exported Dubias ${commit}, ${models.length} models, bank ${bank.built_at}`);
