// SPDX-FileCopyrightText: The OpenArtifact Authors
//
// SPDX-License-Identifier: AGPL-3.0-or-later

'use strict';

const {spawnSync} = require('node:child_process');

const result = spawnSync('go', [
  'test', '-tags=integration', './internal/storage',
  '-run', '^TestGitHubActionsLive$', '-count=1', '-v',
], {
  env: {...process.env, OPENARTIFACT_TEST_GITHUB_CACHE: '1'},
  stdio: 'inherit',
});
if (result.error) throw result.error;
process.exitCode = result.status ?? 1;
