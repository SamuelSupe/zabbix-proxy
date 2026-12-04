# Third-party notices

- The Zabbix 6.0 Linux and Windows templates are pinned to [upstream commit cd5d20a](https://github.com/zabbix/zabbix/tree/cd5d20afe2c187f44f102e7c69d8a43f71a4006c/templates). Upstream specifies GPL v2 or later in its [license notice](https://github.com/zabbix/zabbix/blob/cd5d20afe2c187f44f102e7c69d8a43f71a4006c/README). The files keep their upstream terms and the [GPL v2 text](templates/official/6.0/COPYING).
- The Zabbix 7.0 exports retain [Zabbix's AGPLv3 license and provenance](templates/official/7.0/README.md).
- Go dependencies retain their license files in the corresponding source archive under `vendor/`. See [go.mod](go.mod) and [go.sum](go.sum) for the pinned versions.
- The embedded console includes React, React DOM, and Scheduler under the MIT license. Their versions and source package locations are pinned in [web/package-lock.json](web/package-lock.json). See the [bundled MIT license](web/LICENSE.react).
- The Linux executable uses shared libraries supplied by the target distribution. The runtime packages are listed in the [Linux deployment guide](docs-site/src/content/docs/deployment.md).

Zabbix and Zabbix Agent refer to the upstream project and products.
