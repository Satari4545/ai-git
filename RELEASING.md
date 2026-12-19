# Releasing ai-git

The npm package `agentic-git` contains no binary. Its `postinstall` script
(`scripts/install.js`) downloads the binary for the user's platform from:

```text
https://github.com/Satari4545/ai-git-releases/releases/download/v<package.json version>/<asset>
```

It then verifies the matching `<asset>.sha256`. If the release or the checksum
is missing, `npm install` fails. **The binaries for a version must be public
before that version is published to npm.**

## Checklist

1. Update `CHANGELOG.md`: move "Unreleased" under a `vX.Y.Z (date)` heading.
2. Bump `version` in `package.json` and in
   `plugins/agit/.claude-plugin/plugin.json` (the Claude Code plugin). Users
   get a plugin update only when its version changes, and
   `go test ./cmd/agit` fails while the two differ.
3. Validate:

   ```sh
   gofmt -l .                      # must print nothing
   go vet ./...
   go test ./... -count=1
   go run ./cmd/agit --help
   go run ./cmd/agit --version
   node --check scripts/install.js
   npm pack --ignore-scripts --dry-run
   ```

4. Commit, merge to `main`, then tag and push the tag:

   ```sh
   git tag vX.Y.Z
   git push origin vX.Y.Z
   ```

5. Wait for the `release` workflow (below) to finish. Then check that
   `https://github.com/Satari4545/ai-git-releases/releases/tag/vX.Y.Z` lists
   every asset.
6. Publish to npm. Add `--otp <code>` if npm asks for 2FA.

   ```sh
   npm publish
   ```

7. Smoke-test the published package:

   ```sh
   npm install -g agentic-git@X.Y.Z
   agit --version
   ```

## What the `release` workflow does

`.github/workflows/release.yml` runs on any pushed `v*` tag:

- **Runs** `go test ./...`.
- **Builds** with `CGO_ENABLED=0`, `-trimpath`, and
  `-X main.version=<tag>`. The targets are:
  - `agit-linux-amd64`, `agit-linux-arm64`
  - `agit-darwin-amd64`, `agit-darwin-arm64`
  - `agit-windows-amd64.exe`, `agit-windows-arm64.exe`
- **Writes** a `.sha256` file for each binary.
- **Signs** each binary keylessly with Sigstore cosign (`.sig` and `.pem`).
  If the repository is public, it also adds a build provenance attestation.
- **Publishes** all assets to a GitHub release in this repository and to the
  same tag in `Satari4545/ai-git-releases`. That second step needs the
  `RELEASE_PAT` secret.

Only release assets and optional release notes go to `ai-git-releases`. It
never gets source code.

## Local fallback build

Use this only if CI can't publish the release:

```powershell
.\scripts\build-release.ps1 -Version vX.Y.Z
```

The script builds into `dist/` the same targets as CI except
`agit-windows-arm64.exe`, and writes `.sha256` files. It doesn't sign
anything. Upload everything in `dist/` to the `vX.Y.Z` release in
`Satari4545/ai-git-releases`. Without the windows-arm64 asset, `npm install`
on Windows ARM fails for that version.

To test the npm installer against another host, set
`AIGIT_DOWNLOAD_BASE_URL`:

```sh
AIGIT_DOWNLOAD_BASE_URL=https://example.com/agit npm install -g ./agentic-git-X.Y.Z.tgz
```

## Homebrew (not published yet)

`packaging/homebrew/agit.rb.template` is a formula template. Before using it,
update its `license` and `homepage` fields: the template predates the
AGPL-3.0 dual license. Then copy it to `Formula/agit.rb` in a tap repository,
and replace `VERSION` and the `*_SHA256` placeholders with values from the
release's `.sha256` files.

## Never commit

Generated binaries, `dist/`, `vendor/`, `node_modules/`, npm tarballs
(`*.tgz`), or `.agit/`.
