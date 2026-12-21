# Changelog

## [0.5.0](https://github.com/blairham/k3s-provider/compare/v0.4.0...v0.5.0) (2026-12-21)


### Added

* carry the rig's tls and kafka_broker knobs into the descriptor ([#31](https://github.com/blairham/k3s-provider/issues/31)) ([797ae6b](https://github.com/blairham/k3s-provider/commit/797ae6b9ddfefa0b78dc31b2a809a68623866d0a))

## [0.4.0](https://github.com/blairham/k3s-provider/compare/v0.3.0...v0.4.0) (2026-12-20)


### Added

* a compose project's services get kind-aws's static keys ([#29](https://github.com/blairham/k3s-provider/issues/29)) ([4f76762](https://github.com/blairham/k3s-provider/commit/4f767623e133269ef058aaf850738b4b1e9bf0f9))
* a run's manifests get kind-aws's static keys for its S3 and IAM ([#27](https://github.com/blairham/k3s-provider/issues/27)) ([622baed](https://github.com/blairham/k3s-provider/commit/622baed73eaee42083280706357db1c3f28ce32c))
* install a run's services through kind-compose's kind-aws target ([#26](https://github.com/blairham/k3s-provider/issues/26)) ([27f1c73](https://github.com/blairham/k3s-provider/commit/27f1c73a1dc377dcf56dbe51ca6806db633fdce0))
* run kind-aws 0.10.0 ([#24](https://github.com/blairham/k3s-provider/issues/24)) ([3887dd3](https://github.com/blairham/k3s-provider/commit/3887dd35cbc7f4f7e1944cd8c168e6f69fbce752))

## [0.3.0](https://github.com/blairham/k3s-provider/compare/v0.2.0...v0.3.0) (2026-12-19)


### Added

* run the kind-aws this release pins, through kind-compose ([#22](https://github.com/blairham/k3s-provider/issues/22)) ([51bb053](https://github.com/blairham/k3s-provider/commit/51bb053796b7f9d21189e1d2d17b071a8ce528c8))

## [0.2.0](https://github.com/blairham/k3s-provider/compare/v0.1.0...v0.2.0) (2026-12-18)


### ⚠ BREAKING CHANGES

* the formula is no longer updated, and is removed from blairham/homebrew-tap. Require the provider in chaos-lab.yaml instead.

### Added

* stop publishing a Homebrew formula ([#20](https://github.com/blairham/k3s-provider/issues/20)) ([0c0dd58](https://github.com/blairham/k3s-provider/commit/0c0dd580b3cbc0b9db9f2ec07cbe8406db64a4a1))

## [0.1.0](https://github.com/blairham/k3s-provider/compare/v0.0.0...v0.1.0) (2026-12-18)


### Added

* publish each release to the chaos-lab plugin registry ([#18](https://github.com/blairham/k3s-provider/issues/18)) ([02bdc52](https://github.com/blairham/k3s-provider/commit/02bdc5255a24b9c58b7e59703f4d7dabfd69e1f5))

## 0.0.0 (2026-12-17)


### Added

* a Prometheus in each run's k3s cluster, for container usage ([#10](https://github.com/blairham/k3s-provider/issues/10)) ([4ba764b](https://github.com/blairham/k3s-provider/commit/4ba764b74b8c3c2cd4e4f70fd46b5a9e6d6deb4b)), closes [#9](https://github.com/blairham/k3s-provider/issues/9)
* a run's cluster stops when chaos-lab or the provider is killed, and `chaos-lab -keep` keeps it ([47f4a08](https://github.com/blairham/k3s-provider/commit/47f4a087bfce6942dcf4c15540096251d1e414b6))
* deploy a scenario's compose files and declared environment ([#13](https://github.com/blairham/k3s-provider/issues/13)) ([3e16cd1](https://github.com/blairham/k3s-provider/commit/3e16cd1c930952b7b20472e12ae5af5f645833e5)), closes [#4](https://github.com/blairham/k3s-provider/issues/4)
* install a pinned Chaos Mesh in each run's k3s cluster ([#8](https://github.com/blairham/k3s-provider/issues/8)) ([4955bf7](https://github.com/blairham/k3s-provider/commit/4955bf77490b797b0afae7a01e4e72a7b694a733)), closes [#2](https://github.com/blairham/k3s-provider/issues/2)
* k3s-provider, Kubernetes in one container for chaos-lab's container mode ([f5120f8](https://github.com/blairham/k3s-provider/commit/f5120f82c3a8a2989ced04e1f90b9b7bb45201fd))
* kind-aws's RDS, ElastiCache and MSK stand-ins in a run's cluster ([#12](https://github.com/blairham/k3s-provider/issues/12)) ([9590c27](https://github.com/blairham/k3s-provider/commit/9590c270bc6630429c30ff284313101f0a5ecbb0)), closes [#3](https://github.com/blairham/k3s-provider/issues/3)

## Changelog

All notable changes to k3s-provider are recorded here. A release's notes are its section here.
release-please writes every section, the first (0.0.0) included, from the Conventional Commit
titles of the pull requests it carries (see CONTRIBUTING.md); edit a title, not this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Pre-stable releases (`v0.x.y`)
make no API-stability promise.
