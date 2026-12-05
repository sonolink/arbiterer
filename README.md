<div align="center">

![Arbiterer](.github/assets/banner.png)

A GitHub Action that lets your Discord community decide whose contributions get through.

[![License](https://img.shields.io/github/license/sonolink/arbiterer)](LICENSE)
[![Release](https://img.shields.io/github/v/release/sonolink/arbiterer?display_name=tag&sort=semver)](https://github.com/sonolink/arbiterer/releases/latest)
[![Discord](https://img.shields.io/discord/1471146455002775624?label=discord)](https://discord.gg/tPHVWBPedt)
[![Docs](https://img.shields.io/badge/docs-arbiterer.sonolink.dev-blue)](https://arbiterer.sonolink.dev)

</div>

## Overview

Arbiterer checks pull request authors against their linked Discord identity. Authors link their GitHub account to Discord, your optional rules run against that identity, and the check passes or fails. Failed checks can close the pull request automatically, and linking later re-runs the check.

## Quick start

1. Install the [Arbiterer GitHub App](https://github.com/apps/arbiterer) on your repository or organization.
2. Set up a dedicated workflow in `.github/workflows/`:

```yaml
name: Arbiterer

on:
  pull_request_target:
    types: [opened, synchronize, reopened]

permissions:
  contents: read
  pull-requests: write
  id-token: write

jobs:
  arbiterer:
    runs-on: ubuntu-latest
    steps:
      - uses: sonolink/arbiterer@v1
        with:
          exempt-associations: OWNER,MEMBER,COLLABORATOR
          rules: |
            if (!user.mfa_enabled) {
              core.setFailed("Enable two-factor authentication on your Discord account.");
              return;
            }

            const member = await resolveMember("1471146455002775624");
            if (!member) {
              core.setFailed("Join the server at https://discord.gg/tPHVWBPedt.");
            }
```

Authors must link their Discord account, then the rules run against it. Here, they need MFA enabled and membership in the given server. `rules` is optional; leave it out to only require linking.

Rules are plain JavaScript with three helpers:  
- `user`: the author's Discord user object
- `resolveMember(guildId)`: their member object in a server, or `null` if they aren't in it
- `core.setFailed(message)`: fails the check and shows `message` to the contributor

## Documentation

The full documentation is available at https://arbiterer.sonolink.dev. It includes guides on setup, configuration, and writing rules, along with examples of different ways to use Arbiterer.

## Contributors
This project wouldn't be possible without the dedication and support of our contributors.  
<br>
![Contributors](https://contributors-table.vercel.app/image?repo=sonolink/arbiterer&width=50&columns=15)

## License

Apache License 2.0. See the [License File](LICENSE).

<br>

<p align="center">
 <img src="https://raw.githubusercontent.com/catppuccin/catppuccin/main/assets/footers/gray0_ctp_on_line.svg?sanitize=true" />
</p>

<p align="center">
        <i><code>&copy; 2026 <a href="https://github.com/sonolink">SonoLink Development Team</a></code></i>
</p>
