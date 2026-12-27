# Desktop releases

Prism publishes installers through GitHub Releases in the public `deLiseLINO/prism` repository. The packaged updater reads release assets without a GitHub token. The release workflow does not use a separate update server or storage credentials.

## Publish a release

1. Make the repository public before distributing installers. GitHub Releases in a private repository are not an anonymous update feed.
2. Merge the release changes and set `apps/desktop/package.json` to the base version `X.Y.Z`, including for prereleases. Configure `MAC_CSC_LINK` and `MAC_CSC_KEY_PASSWORD` as GitHub Actions secrets for a single, persistent macOS code-signing certificate and private key. Use the same identity for every release. `MAC_CSC_LINK` is a base64-encoded PKCS#12 file; keep the unencoded private key out of the repository. The release job rejects missing signing credentials.
3. Create and push a new `vX.Y.Z`, `vX.Y.Z-beta.N`, or `vX.Y.Z-rc.N` tag on that commit. Pushing the tag does not publish: run the `Release` workflow manually and enter the full version.
4. Leave `dry_run: true` for the first run. Inspect the generated artifacts and checksums. Then run the workflow again with `dry_run: false` to publish the immutable GitHub Release. Do not reuse a tag whose release already exists.
5. After the workflow succeeds, inspect the GitHub Release assets and `SHA256SUMS`. A release publishes the manifests for its own channel: `latest*` for a stable tag, `beta*` for `-beta.N`, `rc*` for `-rc.N`. A `vX.Y.Z-beta.N` or `vX.Y.Z-rc.N` tag creates a prerelease. With the RC switch in Experimental on, a build installs the newest RC or stable release and never downgrades. RC builds start with it on. Off follows stable releases, even when that means going back from a newer RC. A beta build checks beta and stable releases. The workflow updates the Homebrew cask for stable and RC releases, but not beta releases. RC builds up to 0.1.0-rc.51 see only RC releases, so after a stable release publish the next version's first RC to reach them.
6. Install an older published build, publish a higher version, and check downloading and applying the update on macOS, Windows, and Linux AppImage. A build made before updater support needs manual reinstall first. Linux self-update requires launching the AppImage from a writable directory. If that directory is not writable, updates are disabled; permission is checked again before the app quits to install.

The publish job verifies the sizes and SHA-512 values in the update manifests with `apps/desktop/scripts/verify-update-feed.mjs`. The update payloads and manifests are attached to the same immutable version release. Publishing credentials stay in GitHub Actions.

## macOS builds on Linux

The release workflow builds, signs and packs both macOS apps on a Linux runner, because GitHub's Mac runners can take many minutes to start. `apps/desktop/scripts/package-macos.mjs` signs with [rcodesign](https://github.com/indygreg/apple-platform-rs) and makes the DMGs with [libdmg-hfsplus](https://github.com/mozilla/libdmg-hfsplus). Before changing that script or the versions of these tools, check a dry run's artifacts on a Mac with `codesign --verify --deep --strict` and `hdiutil verify`.

The window blur addon needs Apple's SDK, so its build is committed in `apps/desktop/native/window-material/prebuilt`. After changing `WindowMaterial.m`, run `node apps/desktop/scripts/build-window-material-addon.mjs` on a Mac and commit the result. A test fails if the committed build is older than the source.

## macOS without a Developer ID

The release contains a signed app, unsigned DMGs, and signed app ZIPs for updates. Squirrel.Mac checks the new app against the installed app's designated code-signing requirement. The signing identity must stay the same across versions. An ad-hoc signature (`codesign -s -`) changes with the app's contents and cannot replace this identity. Do not re-sign a downloaded copy: that breaks the link to the next update.

A self-signed certificate is enough to establish update continuity, but Apple does not trust it as a Developer ID certificate. The app is not notarized. Download the correct DMG from the GitHub Release, compare its SHA-256 with `SHA256SUMS`, copy `Prism.app` into Applications, then try to open it. If macOS blocks it and you trust the source, follow [Apple's Open Anyway instructions](https://support.apple.com/en-us/102445) in **System Settings → Privacy & Security**. Do not disable Gatekeeper system-wide.

To make a new code-signing identity for CI, create one self-signed code-signing certificate with its private key and export them together to a password-protected PKCS#12 file. If exporting with OpenSSL 3, use `openssl pkcs12 -export -legacy`, so that the file can also be imported into a macOS keychain. Store that file only in the `MAC_CSC_LINK` secret as base64, and store its export password in `MAC_CSC_KEY_PASSWORD`. Before releasing, confirm that both the old and new signed apps pass `codesign --verify --deep --strict` and that the new app satisfies the old app's designated requirement. Losing or rotating this private key breaks automatic updates from previously installed builds.

## Update trust

Windows and Linux installers are also unsigned. Their updater verifies SHA-512 from the GitHub Release metadata, but that does not prove publisher identity if someone can replace both the manifest and the installer. Protect repository write access and release publishing permissions. Windows may display an unknown-publisher warning. Do not present these builds as signed or notarized.
