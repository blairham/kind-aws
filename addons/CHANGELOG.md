# Changelog

## 0.0.0 (2026-12-26)


### ⚠ BREAKING CHANGES

* Go importers go back to github.com/blairham/kind-aws and github.com/blairham/kind-aws/addons.
* Go importers of github.com/blairham/kind-aws and github.com/blairham/kind-aws/addons switch to the kindstack-io paths.

### Added

* **addons:** the cluster add-ons as a cluster-providers add-on ([#157](https://github.com/blairham/kind-aws/issues/157)) ([b2582f8](https://github.com/blairham/kind-aws/commit/b2582f8c947453ab5ee4c14e7bb93a8d91f3d2ab))
* **addons:** the data services as a cluster-providers add-on ([#154](https://github.com/blairham/kind-aws/issues/154)) ([4f57f56](https://github.com/blairham/kind-aws/commit/4f57f56741fa987a7a9360131b727a49251aad39))
* **addons:** the services add-on does what kind-compose's target plugin does ([#167](https://github.com/blairham/kind-aws/issues/167)) ([5d5f847](https://github.com/blairham/kind-aws/commit/5d5f847e8f6deb6ebdff0522ac73f963cfe64772))


### Fixed

* **addons:** Pod Identity and metrics-server on k3s, proven in the grid ([#162](https://github.com/blairham/kind-aws/issues/162)) ([6a0b1ba](https://github.com/blairham/kind-aws/commit/6a0b1baae6cd26e05d61c3d7ac4f28270cb7055d))
* **addons:** use a cluster's own cert-manager and metrics-server ([#156](https://github.com/blairham/kind-aws/issues/156)) ([eddbd2e](https://github.com/blairham/kind-aws/commit/eddbd2e40a6970377fa12a1993d341be21575745))
* **alb:** publish through the cluster's own load balancer on other clusters ([#163](https://github.com/blairham/kind-aws/issues/163)) ([deb00ac](https://github.com/blairham/kind-aws/commit/deb00acb4cfb22a5be1e9f6a402c2dd586102bb9))


### Reverted

* move kind-aws back to github.com/blairham/kind-aws ([#161](https://github.com/blairham/kind-aws/issues/161)) ([eda20a9](https://github.com/blairham/kind-aws/commit/eda20a9cc799f3fdd7fc21b29bb073129488ae84))


### Refactoring

* move the Go modules to github.com/kindstack-io/kind-aws ([#158](https://github.com/blairham/kind-aws/issues/158)) ([69d0272](https://github.com/blairham/kind-aws/commit/69d027257435b28744e5c7394cbfedac4f6992f5))
