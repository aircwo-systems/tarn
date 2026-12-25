# Tarn

<p align="center">
  <img src="logo.svg" alt="Tarn logo" width="140"/>
</p>

<p align="center">
  <strong>Local cloud, free and fast.</strong>
</p>

<p align="center">
  <a href="https://github.com/aircwo-systems/tarn/releases/latest"><img src="https://img.shields.io/github/v/release/aircwo-systems/tarn?include_prereleases&label=version" alt="Latest Release" /></a>
  <a href="https://aircwo-systems.github.io/tarn/"><img src="https://img.shields.io/badge/docs-online-007a5a" alt="Docs" /></a>
  <a href="LICENSE"><img src="https://img.shields.io/badge/license-Apache%202.0-blue" alt="License" /></a>
</p>

Tarn emulates AWS on your own machine, for local development and testing. It is a single binary that needs no configuration, and it is free under Apache 2.0.

This repository holds the releases, the docs site and the issues.

## Install

On macOS and Linux:

```bash
curl -fsSL https://aircwo-systems.github.io/tarn/install.sh | sh
tarn start
```

On Windows, download `tarn-windows-amd64.zip` from the [latest release](https://github.com/aircwo-systems/tarn/releases/latest) and put `tarn.exe` on your `PATH`.

Then point the AWS CLI, an SDK or Terraform at Tarn:

```bash
export AWS_ENDPOINT_URL=http://127.0.0.1:4566
export AWS_ACCESS_KEY_ID=test
export AWS_SECRET_ACCESS_KEY=test
export AWS_DEFAULT_REGION=us-east-1
```

To update later, run `tarn update`.

## Documentation

- [Getting Started](https://aircwo-systems.github.io/tarn/guide/getting-started.html)
- [Installation](https://aircwo-systems.github.io/tarn/guide/installation.html)
- [Configuration](https://aircwo-systems.github.io/tarn/guide/configuration.html)
- [Terraform](https://aircwo-systems.github.io/tarn/guide/terraform.html)
- [Services](https://aircwo-systems.github.io/tarn/services/)
- [API Coverage](https://aircwo-systems.github.io/tarn/reference/api-coverage.html)

## Status

Tarn is in beta. Expect breaking changes, and don't use it for production workloads.

Found a bug, or missing an AWS call? [Open an issue](https://github.com/aircwo-systems/tarn/issues).
