# CI and release

| Event | Workflow | Result |
| --- | --- | --- |
| PR opened, updated, reopened, or marked ready | `ci.yml` | Build, `go vet`, race-enabled unit tests, and real ClickHouse Docker E2E. Same-repository PRs with package permissions also build a preview image and run E2E with its binary. |
| Scheduled or manual run | `ci.yml` | Run build, unit tests, and Docker E2E. |
| Same-repository PR merged into the default branch with a `feat:`, `fix:`, or `refactor:` title | `release.yml` | Promote the tested image to GHCR and publish the cross-platform CLI binaries in a GitHub Release. |

The PR E2E job runs for draft and fork PRs as well. Fork runs use read-only permissions and follow the repository's GitHub Actions approval policy.

## Preview and promotion

The preview builds one Linux image for `amd64` and `arm64`, tagged `dirty-pr<PR>-<head8>-<run>.<attempt>`. CI extracts the binary from the published image digest and runs it against the real ClickHouse fixture. A 30-day artifact records the tested Git tree and image digest.

Release reuses a successful preview when its Git tree matches the merge commit. When a preview is missing or the tree changed, Release calls CI to test the exact merge commit first. `refactor:` increments the major version, `feat:` the minor version, and `fix:` the patch version. Conventional scopes such as `feat(cli):` are supported.
