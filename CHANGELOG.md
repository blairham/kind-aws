# Changelog

All notable changes to kind-eks are recorded here. A release's notes are its section here.
release-please writes every section, the first (0.0.0) included, from the Conventional Commit
titles of the pull requests it carries (see CONTRIBUTING.md); edit a title, not this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and the project
adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html). Pre-stable releases (`v0.x.y`)
make no API-stability promise.

## [0.24.0](https://github.com/blairham/kind-aws/compare/v0.23.0...v0.24.0) (2026-12-30)


### Added

* point kind-aws at localcloud-aws, its new home ([#191](https://github.com/blairham/kind-aws/issues/191)) ([2074e06](https://github.com/blairham/kind-aws/commit/2074e0637b42a1332e3023a6646ea4e0d3f10287)), closes [#190](https://github.com/blairham/kind-aws/issues/190)

## [0.23.0](https://github.com/blairham/kind-aws/compare/v0.22.0...v0.23.0) (2026-12-27)


### ⚠ BREAKING CHANGES

* **command:** kind-aws no longer serves kind-compose's target provider contract. It was removed early, because kind-compose 0.18 dropped the protocol; the "two more releases" notice from #174 never shipped in a release. Earlier plugin versions stay in the registry, so projects pinned to kind-compose 0.17 keep working.

### Added

* **command:** deprecate the kind-compose target provider plugin ([#174](https://github.com/blairham/kind-aws/issues/174)) ([105de83](https://github.com/blairham/kind-aws/commit/105de837204b74aab0fd12055a64afe132385ab3))
* **command:** remove the kind-compose target provider plugin ([#179](https://github.com/blairham/kind-aws/issues/179)) ([ac7d46e](https://github.com/blairham/kind-aws/commit/ac7d46e3957d1c5e8e9c2203bf3225b902869356)), closes [#178](https://github.com/blairham/kind-aws/issues/178)

## [0.22.0](https://github.com/blairham/kind-aws/compare/v0.21.1...v0.22.0) (2026-12-27)


### Added

* **provider:** clusterOnly and mounts options, and honor mountHome ([#172](https://github.com/blairham/kind-aws/issues/172)) ([0511ce2](https://github.com/blairham/kind-aws/commit/0511ce2e66951ee59bb9388cff31456e32439c59))

## [0.21.1](https://github.com/blairham/kind-aws/compare/v0.21.0...v0.21.1) (2026-12-26)


### Chores

* release 0.21.1 ([#170](https://github.com/blairham/kind-aws/issues/170)) ([7602214](https://github.com/blairham/kind-aws/commit/7602214c4e08cba69e30dd702f431ef25feb629b))

## [0.21.0](https://github.com/blairham/kind-aws/compare/v0.20.1...v0.21.0) (2026-12-26)


### Added

* **addons:** the services add-on does what kind-compose's target plugin does ([#167](https://github.com/blairham/kind-aws/issues/167)) ([5d5f847](https://github.com/blairham/kind-aws/commit/5d5f847e8f6deb6ebdff0522ac73f963cfe64772))

## [0.20.1](https://github.com/blairham/kind-aws/compare/v0.20.0...v0.20.1) (2026-12-26)


### Fixed

* **release:** ignore go.work.sum, which the release tests leave behind ([#165](https://github.com/blairham/kind-aws/issues/165)) ([0e9db19](https://github.com/blairham/kind-aws/commit/0e9db195839f754d6fb3e12f154e9215b2f964bb))

## [0.20.0](https://github.com/blairham/kind-aws/compare/v0.19.0...v0.20.0) (2026-12-26)


### ⚠ BREAKING CHANGES

* Go importers go back to github.com/blairham/kind-aws and github.com/blairham/kind-aws/addons.
* Go importers of github.com/blairham/kind-aws and github.com/blairham/kind-aws/addons switch to the kindstack-io paths.

### Added

* **addons:** the cluster add-ons as a cluster-providers add-on ([#157](https://github.com/blairham/kind-aws/issues/157)) ([b2582f8](https://github.com/blairham/kind-aws/commit/b2582f8c947453ab5ee4c14e7bb93a8d91f3d2ab))
* **addons:** the data services as a cluster-providers add-on ([#154](https://github.com/blairham/kind-aws/issues/154)) ([4f57f56](https://github.com/blairham/kind-aws/commit/4f57f56741fa987a7a9360131b727a49251aad39))


### Fixed

* **addons:** Pod Identity and metrics-server on k3s, proven in the grid ([#162](https://github.com/blairham/kind-aws/issues/162)) ([6a0b1ba](https://github.com/blairham/kind-aws/commit/6a0b1baae6cd26e05d61c3d7ac4f28270cb7055d))
* **addons:** use a cluster's own cert-manager and metrics-server ([#156](https://github.com/blairham/kind-aws/issues/156)) ([eddbd2e](https://github.com/blairham/kind-aws/commit/eddbd2e40a6970377fa12a1993d341be21575745))
* **alb:** publish through the cluster's own load balancer on other clusters ([#163](https://github.com/blairham/kind-aws/issues/163)) ([deb00ac](https://github.com/blairham/kind-aws/commit/deb00acb4cfb22a5be1e9f6a402c2dd586102bb9))


### Reverted

* move kind-aws back to github.com/blairham/kind-aws ([#161](https://github.com/blairham/kind-aws/issues/161)) ([eda20a9](https://github.com/blairham/kind-aws/commit/eda20a9cc799f3fdd7fc21b29bb073129488ae84))


### Refactoring

* move the Go modules to github.com/kindstack-io/kind-aws ([#158](https://github.com/blairham/kind-aws/issues/158)) ([69d0272](https://github.com/blairham/kind-aws/commit/69d027257435b28744e5c7394cbfedac4f6992f5))

## [0.19.0](https://github.com/blairham/kind-aws/compare/v0.18.0...v0.19.0) (2026-12-25)


### ⚠ BREAKING CHANGES

* **cli:** status and services status exit 5, not 1, when their check finds a problem, and wrong command lines exit 2, not 1.
* **provider:** a project whose bind mounts live under the home directory needs mountHome: true in its kind-aws.yml before the provider creates its cluster. Files that adopt a context, and clusters made by kind-aws create, are unaffected.

### Added

* **cli:** JSON output and stable exit codes ([#143](https://github.com/blairham/kind-aws/issues/143)) ([da9b101](https://github.com/blairham/kind-aws/commit/da9b10143544ae17f976cc4d30bba702707abb38))
* **cluster:** label nodes with their zone, region and instance type ([#144](https://github.com/blairham/kind-aws/issues/144)) ([3cb406c](https://github.com/blairham/kind-aws/commit/3cb406c4c41571fa89307eca3bfa15c1cd64817b))
* **provider:** kind-aws as a cluster-providers provider ([#146](https://github.com/blairham/kind-aws/issues/146)) ([80a52bc](https://github.com/blairham/kind-aws/commit/80a52bc2793f63168194d6f5084bddd3c8107f15))
* **provider:** report the ECR stand-in's push address in the kind handle ([#136](https://github.com/blairham/kind-aws/issues/136)) ([0238529](https://github.com/blairham/kind-aws/commit/02385295a2af3b8204d30b0e7f78e9e64e9ffde7)), closes [#135](https://github.com/blairham/kind-aws/issues/135)
* **provider:** the last project out deletes the cluster, and takeOwnership hands over a kind-aws create cluster ([#138](https://github.com/blairham/kind-aws/issues/138)) ([f8e7a8d](https://github.com/blairham/kind-aws/commit/f8e7a8df1711ced2ecfa3e013750fbbf52289cc9))
* **provider:** warn when a file's cluster sections differ from the installed config ([#139](https://github.com/blairham/kind-aws/issues/139)) ([c5ee564](https://github.com/blairham/kind-aws/commit/c5ee564e1ed085e9a474fbf57243a8ea4f59b220))
* **services:** create an instance's buckets in its SeaweedFS pod ([#147](https://github.com/blairham/kind-aws/issues/147)) ([0d78e98](https://github.com/blairham/kind-aws/commit/0d78e988278e631420302c882b144352b8f38de0))


### Fixed

* **podidentity:** fail closed when the webhook cannot answer ([#140](https://github.com/blairham/kind-aws/issues/140)) ([cc22b5e](https://github.com/blairham/kind-aws/commit/cc22b5ec5a5f6f133f99c84707f862d9c1109c1b))
* **provider:** mount the home directory only when the file asks ([#141](https://github.com/blairham/kind-aws/issues/141)) ([f0ad0e4](https://github.com/blairham/kind-aws/commit/f0ad0e46b43c7ead1d4bd3692dcbe8ef2aaf6f72))
* **provider:** offer MSK Serverless clusters as provided services ([#142](https://github.com/blairham/kind-aws/issues/142)) ([0fbccb0](https://github.com/blairham/kind-aws/commit/0fbccb0ae6ad3b1fcd33f5f52ecdfb80084e4d24))

## [0.18.0](https://github.com/blairham/kind-aws/compare/v0.17.1...v0.18.0) (2026-12-23)


### Added

* **services:** keep CoreDNS sections in the EKS add-on's configuration values ([#132](https://github.com/blairham/kind-aws/issues/132)) ([9b8d0a6](https://github.com/blairham/kind-aws/commit/9b8d0a6ab2b84f7939ad84b998adda4b55843a11))


### Fixed

* **provider:** let a project's pods use another project's S3 ([#134](https://github.com/blairham/kind-aws/issues/134)) ([a875feb](https://github.com/blairham/kind-aws/commit/a875febd61332e51e9e281e5acfef49f65744841)), closes [#124](https://github.com/blairham/kind-aws/issues/124)

## [0.17.1](https://github.com/blairham/kind-aws/compare/v0.17.0...v0.17.1) (2026-12-22)


### Fixed

* **provider:** record the project before waiting, so a failed install keeps the cluster owned ([#130](https://github.com/blairham/kind-aws/issues/130)) ([cb5e019](https://github.com/blairham/kind-aws/commit/cb5e0198b02c583610199fefe29dcd3efa19f8da)), closes [#129](https://github.com/blairham/kind-aws/issues/129)

## [0.17.0](https://github.com/blairham/kind-aws/compare/v0.16.0...v0.17.0) (2026-12-22)


### Added

* **provider:** RDS instances provide postgres and mysql, with the password as a secret ([#120](https://github.com/blairham/kind-aws/issues/120)) ([f069305](https://github.com/blairham/kind-aws/commit/f069305e7217b298bf593a12a7596929a79ec124)), closes [#119](https://github.com/blairham/kind-aws/issues/119)

## [0.16.0](https://github.com/blairham/kind-aws/compare/v0.15.0...v0.16.0) (2026-12-22)


### Added

* **provider:** MSK clusters provide the kafka capability ([#114](https://github.com/blairham/kind-aws/issues/114)) ([ded9d4c](https://github.com/blairham/kind-aws/commit/ded9d4c396165c83a9d7a322f585136bf56be229))


### Fixed

* **services:** uninstall as an identity bound to docs/rbac.yaml ([#117](https://github.com/blairham/kind-aws/issues/117)) ([c820831](https://github.com/blairham/kind-aws/commit/c8208314d55c4a97e85bfd47147e26d0dcf720c0))

## [0.15.0](https://github.com/blairham/kind-aws/compare/v0.14.0...v0.15.0) (2026-12-21)


### Added

* **msk:** broker.rack and growing an installed cluster ([#109](https://github.com/blairham/kind-aws/issues/109)) ([0557ade](https://github.com/blairham/kind-aws/commit/0557ade83f849dd7d875ad2ab4906d50260d8c14))
* **msk:** Kafka ACLs with MSK's authorizer defaults ([#111](https://github.com/blairham/kind-aws/issues/111)) ([9b17ba2](https://github.com/blairham/kind-aws/commit/9b17ba2ad5b325e64ff0565d0a988c19dd2a2db2))
* **msk:** MSK Serverless stand-in ([#112](https://github.com/blairham/kind-aws/issues/112)) ([64bc781](https://github.com/blairham/kind-aws/commit/64bc78128927f95528decc8bdd9cc97a1807bc87))

## [0.14.0](https://github.com/blairham/kind-aws/compare/v0.13.0...v0.14.0) (2026-12-21)


### Added

* **msk:** mutual TLS with AWS Private CA on 9094 ([#107](https://github.com/blairham/kind-aws/issues/107)) ([16679b7](https://github.com/blairham/kind-aws/commit/16679b7740fd397980d345caa163bfad96157871))

## [0.13.0](https://github.com/blairham/kind-aws/compare/v0.12.0...v0.13.0) (2026-12-21)


### Added

* **elasticache:** cluster mode enabled, with AWS's configuration and node endpoints ([#106](https://github.com/blairham/kind-aws/issues/106)) ([413f75f](https://github.com/blairham/kind-aws/commit/413f75f55cf10018e9a69b065f7607289af4faf8))
* **elasticache:** IAM users log in with Pod Identity's credentials through localiam ([#104](https://github.com/blairham/kind-aws/issues/104)) ([be6ee75](https://github.com/blairham/kind-aws/commit/be6ee756496f883e8f47d7349e69a0f8e460af9c))
* **msk:** IAM access control through localiam, on 9098 with both SASL mechanisms ([#105](https://github.com/blairham/kind-aws/issues/105)) ([9e7e861](https://github.com/blairham/kind-aws/commit/9e7e861fefb4d758a7a6cb8dc064d1a1b9339016))
* **podidentity:** a labeled pod trusts kind-aws's CAs without code changes ([#103](https://github.com/blairham/kind-aws/issues/103)) ([cfa9f1c](https://github.com/blairham/kind-aws/commit/cfa9f1c6d1a5ef5b6734ef1391dd67a16d2b7268))
* **services:** a stand-in that never gets ready says why ([#102](https://github.com/blairham/kind-aws/issues/102)) ([9619f78](https://github.com/blairham/kind-aws/commit/9619f78692be7e6b2ff12e899782665b3af6656e))


### Fixed

* **rds:** Postgres without IAM authentication serves TLS and honors rds.force_ssl ([#100](https://github.com/blairham/kind-aws/issues/100)) ([99cfad6](https://github.com/blairham/kind-aws/commit/99cfad6abb940c87fd31203cc28be55a3e0ef953))

## [0.12.0](https://github.com/blairham/kind-aws/compare/v0.11.0...v0.12.0) (2026-12-20)


### Added

* a provider file can adopt a vcluster, with Pod Identity on its host ([#98](https://github.com/blairham/kind-aws/issues/98)) ([a83885b](https://github.com/blairham/kind-aws/commit/a83885b96e1ccec51c045033144ba60fdd37eb84))

## [0.11.0](https://github.com/blairham/kind-aws/compare/v0.10.0...v0.11.0) (2026-12-20)


### Added

* offer the project's S3 endpoint as KIND_AWS_S3_ENDPOINT ([#94](https://github.com/blairham/kind-aws/issues/94)) ([fa1a0a4](https://github.com/blairham/kind-aws/commit/fa1a0a4e84b76d302a87e85f1eb954c2a1e7244e))
* Pod Identity for a kind-compose project in a vcluster ([#96](https://github.com/blairham/kind-aws/issues/96)) ([11df8cd](https://github.com/blairham/kind-aws/commit/11df8cd3d81caaaab6edb73f1719753916d453d1))

## [0.10.0](https://github.com/blairham/kind-aws/compare/v0.9.0...v0.10.0) (2026-12-19)


### Added

* Pod Identity, credentials and the CA for a provider target's project ([#92](https://github.com/blairham/kind-aws/issues/92)) ([a7da0de](https://github.com/blairham/kind-aws/commit/a7da0ded1429ea131af899ef00b39ccb001e0786))

## [0.9.0](https://github.com/blairham/kind-aws/compare/v0.8.0...v0.9.0) (2026-12-18)


### Added

* serve kind-compose's target provider contract ([#88](https://github.com/blairham/kind-aws/issues/88)) ([909617c](https://github.com/blairham/kind-aws/commit/909617cfcaa4b53654bcb2b34bad643dec10a74f))

## [0.8.0](https://github.com/blairham/kind-aws/compare/v0.7.0...v0.8.0) (2026-12-18)


### Added

* RDS for PostgreSQL, with IAM database authentication as RDS does it ([#85](https://github.com/blairham/kind-aws/issues/85)) ([8aa9bb7](https://github.com/blairham/kind-aws/commit/8aa9bb76ea1d79fbb03ad86b68de750feecb1ac9)), closes [#52](https://github.com/blairham/kind-aws/issues/52)

## [0.7.0](https://github.com/blairham/kind-aws/compare/v0.6.0...v0.7.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* an IAM user must exist in MySQL, created as on RDS, or its token is refused.

### Added

* RDS IAM sessions run as their own database user ([#82](https://github.com/blairham/kind-aws/issues/82)) ([7014e7e](https://github.com/blairham/kind-aws/commit/7014e7ed38ed265ba71788f0687fbde1ba481569))
* S3 in a services instance ([#79](https://github.com/blairham/kind-aws/issues/79)) ([dee7024](https://github.com/blairham/kind-aws/commit/dee7024d897159b3a2b1ff3ea9905f9e3e9c9b22))
* the RDS IAM proxy serves a certificate from the cluster's CA ([#81](https://github.com/blairham/kind-aws/issues/81)) ([9ca9f0a](https://github.com/blairham/kind-aws/commit/9ca9f0a0dfc3082148f82945e9d0cb09662e9897))


### Fixed

* the MSK brokers can write a volume that is not world-writable ([#77](https://github.com/blairham/kind-aws/issues/77)) ([6344468](https://github.com/blairham/kind-aws/commit/634446848e434eeb233aa49e3670367105eadc26))

## [0.6.0](https://github.com/blairham/kind-aws/compare/v0.5.0...v0.6.0) (2026-12-17)


### Added

* Pod Identity associations have no static keys ([#75](https://github.com/blairham/kind-aws/issues/75)) ([313a9d7](https://github.com/blairham/kind-aws/commit/313a9d79497d617c8ee4640f5413cb01ee0eacda))


### Fixed

* a killed association change blocks the next for 15 seconds, not ten minutes ([#69](https://github.com/blairham/kind-aws/issues/69)) ([ea1941c](https://github.com/blairham/kind-aws/commit/ea1941c09b864090f4d0863e57ac93b299f58dd4))
* quote what a request says in the webhook's and agent's logs ([#71](https://github.com/blairham/kind-aws/issues/71)) ([fb73790](https://github.com/blairham/kind-aws/commit/fb7379062c0d09c9d3af48cc74c0c42e6f572c14))

## [0.5.0](https://github.com/blairham/kind-aws/compare/v0.4.0...v0.5.0) (2026-12-17)


### Added

* per-pod Pod Identity credentials with EKS session names ([#66](https://github.com/blairham/kind-aws/issues/66)) ([6d6fd61](https://github.com/blairham/kind-aws/commit/6d6fd619792959af1017b75287b822342dd9ab09))
* Pod Identity associations at run time (pod-identity create, delete, list) ([#58](https://github.com/blairham/kind-aws/issues/58)) ([4df50ff](https://github.com/blairham/kind-aws/commit/4df50ff1c299ced2725deb019c79b3e886d5bd82))
* STS stand-in, so get-caller-identity never reaches AWS with Pod Identity keys ([#62](https://github.com/blairham/kind-aws/issues/62)) ([d089909](https://github.com/blairham/kind-aws/commit/d0899091168101ba127a14364fb65c0a8d8c37b2)), closes [#60](https://github.com/blairham/kind-aws/issues/60)


### Fixed

* apply Pod Identity association changes without restarting anything ([#67](https://github.com/blairham/kind-aws/issues/67)) ([91244ae](https://github.com/blairham/kind-aws/commit/91244ae36465d2074d95b4cc150dc576cb261a84))

## [0.4.0](https://github.com/blairham/kind-aws/compare/v0.3.1...v0.4.0) (2026-12-17)


### ⚠ BREAKING CHANGES

* the module path, binary, image and formula are kind-aws, and a cluster created by kind-eks must be deleted and created again.

### Added

* ElastiCache stand-in (Valkey, Redis OSS) at the real endpoint names ([#24](https://github.com/blairham/kind-aws/issues/24)) ([bd4c507](https://github.com/blairham/kind-aws/commit/bd4c50785e9e2be1e22f3df51e01a820552c51e2)), closes [#22](https://github.com/blairham/kind-aws/issues/22)
* keep kind-aws's own kubeconfig current when the API port moves ([#40](https://github.com/blairham/kind-aws/issues/40)) ([79deeeb](https://github.com/blairham/kind-aws/commit/79deeebfef985e929456060b7c80d08f3e5e18e1))
* keep services sections on k3s in coredns-custom ([#48](https://github.com/blairham/kind-aws/issues/48)) ([c8d3ec2](https://github.com/blairham/kind-aws/commit/c8d3ec2a93c2fdf4805712b02b0f38eb13f6f8f4))
* keep the cluster's context in the user's kubeconfig whenever it is reachable ([#34](https://github.com/blairham/kind-aws/issues/34)) ([af6cf14](https://github.com/blairham/kind-aws/commit/af6cf140e018c8e435cea2dfb6c7ad6f272824d1))
* MSK stand-in (Kafka) at the real broker names and ports ([#39](https://github.com/blairham/kind-aws/issues/39)) ([cdc54ec](https://github.com/blairham/kind-aws/commit/cdc54ec0ab894895994644e504764b95f9c2ed62))
* RDS IAM database authentication through localiam ([#55](https://github.com/blairham/kind-aws/issues/55)) ([60638e8](https://github.com/blairham/kind-aws/commit/60638e87d5198dac350c077e0655c24dd07d0b37)), closes [#15](https://github.com/blairham/kind-aws/issues/15)
* services layer installs into any cluster as a namespaced instance ([#47](https://github.com/blairham/kind-aws/issues/47)) ([87bd2cd](https://github.com/blairham/kind-aws/commit/87bd2cded8081aa7981fa89d3850d369aff35ac1))


### Fixed

* accept the root CoreDNS server block on any port, as vcluster serves it ([#51](https://github.com/blairham/kind-aws/issues/51)) ([e0ced7a](https://github.com/blairham/kind-aws/commit/e0ced7a57d4db3e19621d8e9b36b8ce679577385)), closes [#49](https://github.com/blairham/kind-aws/issues/49)


### Refactoring

* rename kind-eks to kind-aws ([#29](https://github.com/blairham/kind-aws/issues/29)) ([578de93](https://github.com/blairham/kind-aws/commit/578de9359bd0cbf6658b147531a0f34059543141)), closes [#28](https://github.com/blairham/kind-aws/issues/28)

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
