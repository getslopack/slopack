# Releasing

Releases are built by [GoReleaser](https://goreleaser.com/) from `.goreleaser.yaml`. CI builds a snapshot of every push, without signing, so a broken release build fails before a tag. A tag `v*` on `main` runs `.github/workflows/release.yml`, which tests again, checks the helper image digest, and publishes a GitHub release. `recipe.SandboxImage` must pin the digest that `.github/workflows/recipe-sandbox.yml` last published, or verify of a project without Docker needs `--on-host`. A tag with a pre-release suffix, such as `v0.1.0-alpha.1`, makes a pre-release.

A release holds, for Linux, macOS, and Windows on amd64 and arm64:

- an archive with the binary, `LICENSE`, `README.md`, and `CHANGELOG.md`; the builds and archives are reproducible from the tagged commit;
- an SPDX SBOM of each archive, by syft;
- `checksums.txt`, signed keyless with cosign: the signature bundle `checksums.txt.sigstore.json` names the release workflow and the tag;
- build provenance of each archive, as a GitHub artifact attestation.

macOS binaries are signed with a Developer ID certificate and notarized by Apple. The release fails if the signing secrets are missing.

## Secrets

Store them as secrets of the `release` environment, which only `release.yml` uses. Limit that environment to tags `v*` in its deployment rules.

| Secret | Content |
|---|---|
| `MACOS_SIGN_P12` | The Developer ID Application certificate with its private key, exported from Keychain Access as `.p12`, in base64: `base64 -i cert.p12` |
| `MACOS_SIGN_PASSWORD` | The password of the `.p12` file |
| `MACOS_NOTARY_ISSUER_ID` | The issuer ID of an App Store Connect API key (Users and Access → Integrations) |
| `MACOS_NOTARY_KEY_ID` | The ID of that key |
| `MACOS_NOTARY_KEY` | The `.p8` file of that key, in base64: `base64 -i AuthKey_XXXX.p8` |

The API key needs the Developer role, at least. Cosign and attestations need no secret: they use the workflow's OIDC token.

## Cut a release

1. In a pull request, move the entries under `Unreleased` in `CHANGELOG.md` to a section for the version, and merge it.
2. Tag the merge commit on `main` and push the tag:

   ```bash
   git switch main && git pull --ff-only
   git tag -a v0.1.0-alpha.1 -m "slopack v0.1.0-alpha.1"
   git push origin v0.1.0-alpha.1
   ```

3. Check the release page, and verify one download as in the [README](../README.md#install).

A failed release can be run again from the Actions tab once the cause is fixed. Never move a published tag: make a new version instead.

The install script at `get.slopack.dev` (repository [getslopack/get](https://github.com/getslopack/get)) downloads `slopack_<version>_<os>_<arch>.tar.gz` and `checksums.txt` from a release, so keep those names when you change `.goreleaser.yaml`.

To try the build locally, without signing or publishing:

```bash
goreleaser release --snapshot --clean --skip=sign,notarize
```
