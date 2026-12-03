import assert from 'node:assert/strict';
import { execFile } from 'node:child_process';
import { mkdir, mkdtemp, readFile, readlink, rm, symlink, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { delimiter, join } from 'node:path';
import { test } from 'node:test';
import { promisify } from 'node:util';

const exec = promisify(execFile);
const previousRelease = 'release.12345678';

async function deploymentFixture(active: boolean) {
  const home = await mkdtemp(join(tmpdir(), 'turnpost-deploy-'));
  const app = join(home, '.local/share/turnpost');
  const units = join(home, '.config/systemd/user');
  const bin = join(home, 'bin');
  const log = join(home, 'systemctl.log');
  await Promise.all([mkdir(join(app, previousRelease), { recursive: true }), mkdir(units, { recursive: true }), mkdir(bin)]);
  await writeFile(join(app, previousRelease, 'turnpost'), '#!/bin/sh\n', { mode: 0o755 });
  await symlink(previousRelease, join(app, 'app'));
  await writeFile(join(units, 'turnpost.service'), 'previous service\n');
  await writeFile(join(bin, 'systemctl'), `#!/bin/sh\nif [ "$2" = is-active ]; then exit ${active ? 0 : 3}; fi\nprintf '%s\\n' "$*" >> "$SYSTEMCTL_LOG"\n`, { mode: 0o755 });
  await writeFile(join(bin, 'go'), `#!/bin/sh\nwhile [ "$#" -gt 0 ]; do\n  if [ "$1" = -o ]; then shift; printf '#!/bin/sh\\n' > "$1"; chmod +x "$1"; exit 0; fi\n  shift\ndone\nexit 1\n`, { mode: 0o755 });
  return {
    home, app, units, log,
    env: { ...process.env, HOME: home, XDG_CONFIG_HOME: join(home, '.config'), PATH: [bin, process.env.PATH].join(delimiter), SYSTEMCTL_LOG: log },
  };
}

test('deployment refuses to proceed while the old AMP service runs', async t => {
  const fixture = await deploymentFixture(true);
  t.after(() => rm(fixture.home, { recursive: true, force: true }));
  const legacyApp = join(fixture.home, '.local/share/amp/app');
  await mkdir(legacyApp, { recursive: true });
  await writeFile(join(legacyApp, 'amp'), '#!/bin/sh\n', { mode: 0o755 });

  await assert.rejects(exec('sh', ['deploy/install.sh'], { env: fixture.env }), /Stop amp\.service/);
  assert.equal(await readlink(join(fixture.app, 'app')), previousRelease);
  assert.equal(await readFile(join(fixture.units, 'turnpost.service'), 'utf8'), 'previous service\n');
  assert.doesNotMatch(await readFile(fixture.log, 'utf8'), /restart/);
});

test('deployment retains the previous release and service file', async t => {
  const fixture = await deploymentFixture(false);
  t.after(() => rm(fixture.home, { recursive: true, force: true }));
  await exec('sh', ['deploy/install.sh'], { env: fixture.env });
  assert.equal(await readlink(join(fixture.app, 'previous')), previousRelease);
  assert.notEqual(await readlink(join(fixture.app, 'app')), previousRelease);
  assert.equal(await readFile(join(fixture.app, 'turnpost.service.previous'), 'utf8'), 'previous service\n');
  assert.ok((await readFile(join(fixture.app, previousRelease, 'turnpost'), 'utf8')).startsWith('#!/bin/sh'));
  assert.match(await readFile(join(fixture.units, 'turnpost.service'), 'utf8'), /\/app\/turnpost/);
  assert.match(await readFile(fixture.log, 'utf8'), /restart turnpost\.service/);
});

test('the Turnpost unit does not depend on the bundled embedding service', async () => {
  const unit = await readFile('deploy/turnpost.service', 'utf8');
  assert.doesNotMatch(unit, /^[ \t]*(?:Wants|Requires|Requisite|BindsTo|Upholds|After)[ \t]*=.*\bllama-embeddings\.service\b/m);
});
