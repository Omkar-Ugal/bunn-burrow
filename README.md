# Bunn Terminal Runtime

Bunn Terminal Runtime is a standalone CLI for creating and attaching to
Firecracker microVMs. The CLI manages each VM in-process; a Bunn daemon is not
required.

## Linux release binary

Initial release archives target Linux/amd64 only. Archives contain the `bunn`
executable and this README. They do not include Firecracker, a guest kernel, a
guest agent, or a root filesystem.

Download the archive, its SPDX and CycloneDX SBOM sidecars, and the SHA256
checksums file attached to the GitHub Release. Keep them together when
verifying:

```sh
sha256sum -c bunn-terminal-runtime_<version>_checksums.txt
tar -xzf bunn-terminal-runtime_<version>_linux_amd64.tar.gz
./bunn-terminal-runtime_<version>_linux_amd64/bunn --version
```

Replace `<version>` with the release version, without a leading `v`.

## Container image

The optional OCI image is a minimal, non-root CLI distribution image. It does
not include Firecracker, a guest kernel, guest agent, root filesystem, or the
host utilities required to run VMs. See
[`docs/container-image.md`](docs/container-image.md) for the architecture,
host requirements, and security considerations.

Build locally without pushing:

```sh
scripts/build-container.sh
scripts/build-container.sh bunn-terminal:0.1.0
docker run --rm bunn-terminal:0.1.0 --version
```

Validate the local image and generate SPDX/CycloneDX SBOMs:

```sh
scripts/validate-container.sh bunn-terminal:0.1.0
```

## Runtime requirements

Running a VM requires a Linux host with Firecracker-compatible KVM access, a
Firecracker executable, and a compatible guest kernel. Provide a guest root
filesystem with a working Bunn guest agent, or use OCI image preparation and
provide the external guest-agent binary with `--guest-agent` or
`BUNN_GUEST_AGENT`.

OCI image preparation requires `mkfs.ext4`. Using `--disk-size` requires
`e2fsck` and `resize2fs`. qcow2-backed storage paths use `qemu-img` and
`qemu-nbd` and require access to NBD devices. Optional VM networking requires
host network/firewall privileges; non-root networking also depends on the
privileged network helper being installed at its configured system path.

The CLI can prepare OCI images from registries, but does not require or run a
Docker daemon. Registry access and any required registry credentials are the
operator's responsibility.

## Runtime prerequisite diagnostics

`bunn terminal run` checks the host prerequisites for the selected run before
preparing an OCI image or starting a VM. It reports only missing prerequisites
to stderr, with the expected location and a suggested resolution; successful
checks stay quiet. Diagnostics do not install packages, download artifacts,
change permissions, or modify host networking. With `--json`, run metadata
continues to be written to stdout.

The check does not contact OCI registries or inspect direct rootfs contents.
A direct rootfs must already contain `/sbin/bunn-agent`.

## Local release validation

Run the complete local validation pipeline:

```sh
bash scripts/validate-all.sh
```

The script sets up pinned validation tools in the user cache, checks Go,
workflow and Docker configuration, builds a local GoReleaser snapshot,
validates SPDX/CycloneDX SBOMs, runs tests and scans the local image. It does
not publish, sign, create tags, or push an image. See
[`docs/ci-cd.md`](docs/ci-cd.md), [`docs/sbom.md`](docs/sbom.md),
[`docs/release-process.md`](docs/release-process.md), and
[`docs/artifact-verification.md`](docs/artifact-verification.md).
