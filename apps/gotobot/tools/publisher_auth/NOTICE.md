# Y2A code provenance

Source project: https://github.com/fqscfqj/Y2A-Auto

Source snapshot: local Windows Y2A-Auto 4.11.1 bundle, built 2026-10-28,
under `_internal/modules`; this directory retains selected
authentication and Bilibili SDK Python modules and associated SDK JSON
resources without credentials, runtime databases or downloaded media.

Independent upstream check (2026-11-25): GitHub tag `4.11.1` resolves to
commit `c5ce9f65a967fd966f8efb250417ebc3af57a674` and its LICENSE is
GPL-3.0, blob `f288702d2fa16d3cdf0035b15a9fcbc552cd88e7`.
The normalized local LICENSE matches the upstream license text.
The former `modules/bili_sdk/video_uploader.py` matches that tag's
normalized source, while the local AcFun and Bilibili uploader modules
differ from the corresponding tag files. Retain both upstream attribution
and local modification records; this check is not a complete per-file
provenance or redistribution-rights review.

These imported files are GPL-3.0 licensed as distributed by the Y2A-Auto
project. The upstream GNU GPL v3 license is included as `LICENSE`.
Bundled Bilibili SDK modules may contain additional original-author
copyright notices. Do not remove copyright and attribution headers.
Review all transitive code provenance and GPL compatibility before any
public distribution of a combined binary/repository.

The credential CLI and Go adapters are newly authored integration code.
They deliberately omit the original Y2A YouTube task manager, delete-on-upload
behavior, downloader and Web server. No real account cookies are copied. The uploaders and publication commands were removed in the Go migration.
