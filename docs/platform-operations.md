# Platform operations and security

Bunn Burrow distributes a Linux/amd64 CLI image and a release archive containing
both the CLI and guest agent. The scratch OCI image does not contain the full
Firecracker runtime. Treat both distribution formats as separate security targets.

## Automated maintenance

Dependabot opens weekly grouped minor/patch Go update PRs independently for the
root and guest-agent modules, plus Actions and Docker base-image updates. Major
updates remain separate for manual review. Review the changelog, CI gate and
security reports before merging; do not automatically merge or deploy updates.

The reusable release validation runs Go tests, race detection, Staticcheck,
workflow lint, script syntax checks, Python tests, documentation link checks,
source-level govulncheck for both modules, artifact validation, SBOM generation,
and Trivy/Grype gates. All jobs must pass before release publication. The weekly
security workflow also supports a manual run and scans with current vulnerability
advisories. Scanner errors and blocking findings fail the corresponding job.

## Security incident runbook

1. Open the failed Actions job, read its summary, and download the scanner report
   artifact. Distinguish a tool/build error from a policy finding.
2. Locate the affected package, installed version, fixed version and artifact
   (image or archive). Check the advisory and compare against govulncheck's
   source-level reachability output; scanner coverage can differ.
3. For a Go dependency, update the affected module using `go get` and `go mod tidy`.
   For Go standard-library findings, verify the actual binary's build toolchain
   and coordinate Go directives and Docker builder changes if needed.
4. Open a reviewable PR. Preserve the HIGH/CRITICAL Trivy/Grype policy; never
   suppress a finding simply to turn the pipeline green. If scanners disagree,
   document the discrepancy and investigate the affected artifact.
5. Build and scan the exact candidate. Release only through the existing signed,
   attested tag pipeline after validation succeeds. If a release is affected,
   communicate the affected versions and replace it with a validated fixed release.
   Do not move or reuse previously published version tags.

## Local developer loop (Linux/amd64)

```sh
bash scripts/validate-automation.sh
bash scripts/validate-go.sh
bash scripts/run-govulncheck.sh
bash scripts/validate-all.sh
```

Full validation needs the project's Go toolchain, Python, Docker/Buildx, and the
host utilities documented by the CI workflow. The security checks require access
to the Go checksum/advisory and scanner databases. No production credentials are
required for the validation workflows.

## Platform evolution

Before introducing a production deployment system, define the actual runtime-host
fleet, privilege boundaries, image/kernel compatibility, persistent storage,
rollback requirements and service-level objectives. The CLI distribution image
is not a deployable Firecracker control plane. Kubernetes, infrastructure as
code, fleet rollout and runtime recovery require those deployment decisions and
integration tests; they are not enabled by these repository checks.
