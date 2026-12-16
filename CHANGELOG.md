# Changelog

All notable changes to kind-eks are recorded here. A release's notes are its section here.
release-please writes every section, the first (0.0.0) included, from the Conventional Commit
titles of the pull requests it carries (see CONTRIBUTING.md); edit a title, not this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Pre-stable releases (`v0.x.y`)
make no API-stability promise.

## [0.3.1](https://github.com/blairham/kind-eks/compare/v0.3.0...v0.3.1) (2026-12-16)


### Fixed

* **release:** pin goreleaser with the bottle push fix ([#20](https://github.com/blairham/kind-eks/issues/20)) ([aa5525b](https://github.com/blairham/kind-eks/commit/aa5525ba984af0cb5a63fadf9358ebb07a27ca31))

## [0.3.0](https://github.com/blairham/kind-eks/compare/v0.2.0...v0.3.0) (2026-12-16)


### Added

* **release:** host the homebrew bottles on GitHub Packages ([#18](https://github.com/blairham/kind-eks/issues/18)) ([f5bede4](https://github.com/blairham/kind-eks/commit/f5bede42154fd7900ace76ee6d239cc6a6bd04df))

## [0.2.0](https://github.com/blairham/kind-eks/compare/v0.1.0...v0.2.0) (2026-12-16)


### Added

* serve HTTPS listeners with certificates from cert-manager (ACM stand-in) ([#16](https://github.com/blairham/kind-eks/issues/16)) ([4c2d0b7](https://github.com/blairham/kind-eks/commit/4c2d0b73f4ab8f30e841ab946d5376388b5185d5)), closes [#10](https://github.com/blairham/kind-eks/issues/10)
* serve Ingresses of class alb (ALB stand-in) ([#14](https://github.com/blairham/kind-eks/issues/14)) ([411e3d6](https://github.com/blairham/kind-eks/commit/411e3d6ebf91f20ace5149dcc1c45da845bda8c6)), closes [#9](https://github.com/blairham/kind-eks/issues/9)


### Fixed

* say when a published port does not reach the cluster ([#12](https://github.com/blairham/kind-eks/issues/12)) ([e8254a9](https://github.com/blairham/kind-eks/commit/e8254a9caeb06cd647f784d51edcc0598c2f8da0)), closes [#11](https://github.com/blairham/kind-eks/issues/11)

## [0.1.0](https://github.com/blairham/kind-eks/compare/v0.0.1...v0.1.0) (2026-12-15)


### Added

* ECR stand-in that nodes pull ECR names from, and kind-eks push ([#7](https://github.com/blairham/kind-eks/issues/7)) ([5af40f2](https://github.com/blairham/kind-eks/commit/5af40f2facd91e6733853054c3e139e8d3594a71)), closes [#6](https://github.com/blairham/kind-eks/issues/6)

## [0.0.1](https://github.com/blairham/kind-eks/compare/v0.0.0...v0.0.1) (2026-12-14)


### Fixed

* sign the release image by digest ([#3](https://github.com/blairham/kind-eks/issues/3)) ([2e2ebd2](https://github.com/blairham/kind-eks/commit/2e2ebd2f7a8f2e9791d18792c2ccb4c5dd3d9dde))

## 0.0.0 (2026-12-14)


### Added

* kind-eks, a kind cluster shaped like EKS ([7a298de](https://github.com/blairham/kind-eks/commit/7a298de57ecf59f68515e7b1d809981bd22f9459))
