# Cookie module source reuse

This ledger records the exact upstream revisions audited in GotoRelay Issue #26. The repository is GPL-3.0; GPL-3.0-derived behavior remains in that project, and the MIT notices below are retained for the adapted components.

| Source and license | Audited entry points | Reuse in this change |
| --- | --- | --- |
| [sdp-downloader](https://github.com/TameyAnderson/sdp-downloader/tree/a26a46fa4d392d0dbd663015da839884810632d3), MIT | [`sdp/cookie_format.py`](https://github.com/TameyAnderson/sdp-downloader/blob/a26a46fa4d392d0dbd663015da839884810632d3/sdp/cookie_format.py), [`bot.py`](https://github.com/TameyAnderson/sdp-downloader/blob/a26a46fa4d392d0dbd663015da839884810632d3/bot.py), [`tests/test_technical_update.py`](https://github.com/TameyAnderson/sdp-downloader/blob/a26a46fa4d392d0dbd663015da839884810632d3/tests/test_technical_update.py) | Ported the Instagram response classifier and order/comment-stable credential fingerprint. The Instagram probe uses the audited fixed endpoint, a bounded body, and no redirects. Its source test cases are reproduced in Go and Python. The source's 15-minute cache and 90-day refresh policy were not adopted. |
| [biliup](https://github.com/biliup/biliup/tree/8204f53a883ae61646520e46f5a1c6238d3862e0), MIT | [`app/ui/UserList.tsx`](https://github.com/biliup/biliup/blob/8204f53a883ae61646520e46f5a1c6238d3862e0/app/ui/UserList.tsx), [`crates/biliup/src/uploader/credential.rs`](https://github.com/biliup/biliup/blob/8204f53a883ae61646520e46f5a1c6238d3862e0/crates/biliup/src/uploader/credential.rs) | Followed the per-account list/action model and serialized credential replacement invariant while keeping GotoRelay's existing vanilla JS UI, file locations, backup behavior, and API. No React or Rust component was copied. |
| [Y2A-Auto](https://github.com/fqscfqj/Y2A-Auto/tree/312fc8dbb4984ca2f57afe7cdc9c361c86728c67), GPL-3.0 | [`modules/bilibili_auth.py`](https://github.com/fqscfqj/Y2A-Auto/blob/312fc8dbb4984ca2f57afe7cdc9c361c86728c67/modules/bilibili_auth.py) | Uses the audited `api.bilibili.com/x/web-interface/nav` response contract: only `code == 0` with `data.isLogin == true` is valid. Missing required cookie fields, challenge, and unknown responses stay distinct. |
| [Tube Archivist](https://github.com/tubearchivist/tubearchivist/tree/5a18613136122dd8fe83d43d95ea1b8af00d79eb), GPL-3.0 | [`backend/download/src/yt_dlp_base.py`](https://github.com/tubearchivist/tubearchivist/blob/5a18613136122dd8fe83d43d95ea1b8af00d79eb/backend/download/src/yt_dlp_base.py) | Uses the private liked-videos playlist (`LL`) with a fresh `yt-dlp` flat-playlist request. A successful empty playlist can verify login; command failure or a malformed response cannot. The source's cached-failure-as-success behavior was excluded. |
| [TMD](https://github.com/leeexx2001/tmd/tree/b23fd8ab2f3a9f2c5128b62636161f8332ab3c98), GPL-3.0 | [`internal/twitter/client.go`](https://github.com/leeexx2001/tmd/blob/b23fd8ab2f3a9f2c5128b62636161f8332ab3c98/internal/twitter/client.go) | Uses the audited authenticated `/home` identity probe with `auth_token`, `ct0`, and `X-Csrf-Token`, without a bearer token. A recognized screen name verifies login; redirects to login are invalid; generic blocks and network failures are unknown. No TMD dependency or retry stack was added. |
| TikTok candidate review | `social-auto-upload` and `social-downloader` as listed in Issue #26 | The reviewed `social-auto-upload` helper can report success after catching an error; `social-downloader` was not license/source-audited. Neither is used. TikTok login state is explicitly `unsupported`. |

The shared Instagram manifest, cookie directory, file lock, `pause`, account identity, and recovery generations continue to be owned by the existing `services/monitor/instagram_pool.py` implementation. Its new admin operations use that same lock, preserve the manifest and runtime state, and return only status/backup metadata. The probe does not switch accounts or clear a pause. Shared-pool files are deliberately excluded from the generic Go `cookiepool` resolver; the UI shows manifest bindings read-only so it cannot create a second Instagram account-selection path.

## MIT license notices

### sdp-downloader

```text
MIT License

Copyright (c) 2026 TameyAnderson

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```

### biliup

```text
MIT License

Copyright (c) 2019 ForgQi

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
```
