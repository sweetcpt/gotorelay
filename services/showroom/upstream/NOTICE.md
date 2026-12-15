# SHOWROOM recorder provenance

Upstream project: showroom-recorder, maintained by vacabun.
Source distribution: https://pypi.org/project/showroom-recorder/0.8.0/
Publisher repository: https://github.com/vacabun/showroom-recorder
PyPI records publishing commit b9f5bde23f647f4e1e774948d2745693d7b4bb38.

The upstream 0.8.0 source archive has SHA-256
`680bdf9c45b155f01ee5a4f56ed749ed2f9e6adc9390a5343ab9f736227232c1`.
Its included LICENSE is the GNU GPL version 3. The adjacent LICENSE
preserves that text (LF SHA-256
`3972dc9744f6499f0f9b2dbf76696f2ae7ad8af9b23dde66d6af86c9dfb36986`).

GotoRelay recovered this locally adapted recorder from its own running
installation on 2026-11-03 (internal commit 1424169f). It contains
modifications to recording, scheduling, upload coordination, configuration,
and media ownership/locking. Its runner and local media lock/transfer
priority modules are not present under those paths in the reference
0.8.0 source distribution. The reference comparison found identical
normalized uploader and showroom_api modules and closely related video
and load_config modules. This is evidence of upstream lineage, not proof
that every local file came from that exact release.

Preserve original author attribution and the GPL license when distributing
these files; provide corresponding source for covered distributions.
Do not treat this notice as clearance of independently contributed or
vendored code for which ownership or permissions remain unverified.
The Bilibili SDK dependency is pinned to `biliup==1.2.1`, published from
https://github.com/ForgQi/bilibiliupload. The production VPS was verified to
have biliup 1.2.1 installed by pip. The vendored uploader API and regression
suite are tested against this version; do not downgrade to the older 0.4.85
pin without a separate compatibility run.