import json
import logging
import pathlib
import sys
import tempfile
import unittest
from unittest import mock


UPSTREAM = pathlib.Path(__file__).with_name("upstream")
if str(UPSTREAM) not in sys.path:
    sys.path.insert(0, str(UPSTREAM))

_MISSING_DEP = None
try:
    from showroom_recorder.services import uploading
except ImportError as exc:
    _MISSING_DEP = exc
    uploading = mock.MagicMock()
    uploading.UploadTask = object


class FakeResponse:
    def __init__(self, payload=None, text="", status_code=200):
        self.content = text.encode() if text else json.dumps(payload).encode()
        self.status_code = status_code
        self.closed = False

    def iter_content(self, chunk_size):
        for offset in range(0, len(self.content), chunk_size):
            yield self.content[offset:offset + chunk_size]

    def raise_for_status(self):
        pass

    def close(self):
        self.closed = True


class VerificationUploader(uploading.UploadTask):
    def __init__(self, file_path, challenge_url):
        super().__init__(max_attempts=3, expected_targets=["acfun"])
        self.file_path = file_path
        self.challenge_url = challenge_url
        self.calls = 0

    def metadata(self):
        return {"target": "acfun", "file_path": self.file_path}

    def upload(self):
        self.calls += 1
        raise uploading.AcFunVerificationRequired(self.challenge_url)


@unittest.skipIf(_MISSING_DEP is not None, f"optional showroom dependency missing: {_MISSING_DEP}")
class AcFunUploadRecoveryTests(unittest.TestCase):
    def test_changed_video_never_finalizes(self):
        uploader = uploading.AcfunUploader.__new__(uploading.AcfunUploader)
        uploader.upload_chunk = mock.Mock()
        uploader.complete_upload = mock.Mock()
        with tempfile.TemporaryDirectory() as temp:
            media = pathlib.Path(temp) / "sample.mp4"
            for replacement in (b"x", b"1234567"):
                media.write_bytes(b"123456")
                def reserve(*args):
                    media.write_bytes(replacement)
                    return 1, "fixture", 4
                uploader.get_token = reserve
                with self.assertRaisesRegex(RuntimeError, "length changed"):
                    uploader.create_douga(str(media), "title", 1, "cover.png")
                uploader.complete_upload.assert_not_called()

    def test_cover_chunk_boundaries_and_untrusted_video_chunk_size(self):
        uploader = uploading.AcfunUploader.__new__(uploading.AcfunUploader)
        uploader.session = mock.Mock()
        uploader.qiniu_url = uploader.cover_url = uploader.token_url = "fixture"
        uploader.session.post.side_effect = [FakeResponse(payload) for payload in (
            {"info": {"token": "fixture"}}, {"url": "fixture"},
            {"taskId": 1, "token": "fixture", "uploadConfig": {"partSize": -1}},
            {"taskId": 1, "token": "fixture", "uploadConfig": {"partSize": 1 << 34}},
        )]
        seen = []
        uploader.upload_chunk = lambda block, index, token: seen.append((index, len(block)))
        uploader.complete_upload = mock.Mock()
        with tempfile.TemporaryDirectory() as temp:
            image = pathlib.Path(temp) / "cover.png"
            with image.open("wb") as f:
                f.truncate((4 << 20) + 7)
            self.assertEqual(uploader.upload_cover(image), "fixture")
        self.assertEqual(seen, [(0, 4 << 20), (1, 7)])
        uploader.complete_upload.assert_called_once_with(2, "fixture")
        for _ in range(2):
            with self.assertRaisesRegex(RuntimeError, "unsafe upload"):
                uploader.get_token("test.mp4", 1)

    def test_ready_postings_prefer_configured_room_then_destination(self):
        with tempfile.TemporaryDirectory() as temp:
            root = pathlib.Path(temp)
            policy = uploading.load_showroom_priority({})
            policy.download = [{"site": "showroom", "account": "priority-room", "priority": 8}]
            policy.upload = {"bilibili": 0, "acfun": 1}
            with mock.patch.object(uploading, "load_showroom_priority", return_value=policy):
                queue = uploading.UploaderQueue(
                    failure_log_path=str(root / "failures.jsonl"),
                    success_log_path=str(root / "successes.jsonl"),
                    intent_log_path=str(root / "intents.jsonl"),
                    cleanup_dir=temp,
                )
            entries = [("normal-room", "bilibili"), ("priority-room", "acfun"), ("priority-room", "bilibili")]
            for i, (room, target) in enumerate(entries):
                media = root / f"recording-{i}.mp4"
                media.write_bytes(b"recording")
                uploader = VerificationUploader(str(media), "unused")
                uploader.room_url_key = room
                uploader.metadata = mock.Mock(return_value={"target": target, "file_path": str(media)})
                queue.put(uploader)

            queue._stop_event.set()
            with mock.patch.object(queue, "_upload_with_retries") as upload:
                queue.run()

            actual = [(call.args[0].room_url_key, call.args[0].metadata()["target"]) for call in upload.call_args_list]
            self.assertEqual(actual, [("priority-room", "bilibili"), ("priority-room", "acfun"), ("normal-room", "bilibili")])

    def test_login_check_uses_profile_api_and_rejects_html(self):
        uploader = uploading.AcfunUploader(cookie_file="unused")
        uploader.session = mock.Mock()
        uploader.session.get.return_value = FakeResponse(
            payload=ValueError("not JSON"), text="<html><title>Creator Center</title></html>"
        )

        self.assertFalse(uploader.test_login())
        self.assertEqual(
            uploader.login_status_url,
            "https://member.acfun.cn/rest/pc-direct/user/personalInfo",
        )

    def test_login_check_accepts_profile_result_zero(self):
        uploader = uploading.AcfunUploader(cookie_file="unused")
        uploader.session = mock.Mock()
        uploader.session.get.return_value = FakeResponse(
            payload={"result": 0, "info": {"userId": 123}}
        )

        self.assertTrue(uploader.test_login())

    def test_sms_verification_error_url_is_classified(self):
        payload = {
            "errMsg": {
                "result": 400011,
                "error_url": "https://app.m.kuaishou.com/zt/unified/tools/verification/verify-sms-unified",
                "error_msg": "",
            },
            "isError": True,
        }

        self.assertTrue(uploading._is_acfun_verification_challenge(payload))
        self.assertFalse(
            uploading._is_acfun_verification_challenge(
                {"errMsg": {"result": 400011, "error_url": "https://member.acfun.cn/submit"}}
            )
        )

    def test_verification_challenge_stops_automatic_upload_retries(self):
        with tempfile.TemporaryDirectory() as temp:
            path = pathlib.Path(temp) / "recording.mp4"
            path.write_bytes(b"recording")
            challenge_url = "https://app.m.kuaishou.com/zt/unified/tools/verification/verify-sms-unified?ticket=secret"
            queue = uploading.UploaderQueue(
                failure_log_path=str(pathlib.Path(temp) / "failures.jsonl"),
                success_log_path=str(pathlib.Path(temp) / "successes.jsonl"),
                intent_log_path=str(pathlib.Path(temp) / "intents.jsonl"),
                cleanup_dir=temp,
            )
            uploader = VerificationUploader(str(path), challenge_url)

            self.assertFalse(queue._upload_with_retries(uploader))

            self.assertEqual(uploader.calls, 1)
            self.assertEqual(uploader.attempt_count, 1)
            self.assertEqual(uploader.verification_url, challenge_url)
            failures = queue.failure_log.read_entries()
            self.assertEqual(len(failures), 1)
            self.assertIn("SMS verification", failures[0]["error"])
            self.assertNotIn("verify-sms-unified", failures[0]["error"])
            self.assertNotIn("verification_url", failures[0])

    def test_acfun_wrapper_exposes_challenge_url_only_in_memory(self):
        with tempfile.TemporaryDirectory() as temp:
            video = pathlib.Path(temp) / "recording.mp4"
            video.write_bytes(b"recording")
            challenge_url = "https://app.m.kuaishou.com/zt/unified/tools/verification/verify-sms-unified?ticket=secret"
            uploader = uploading.UploaderAcfun(
                file_path=str(video),
                room_url_key="room",
                room_name="Idol",
                time_str="20261123_120000",
                cookie_file="unused",
                expected_targets=["acfun"],
            )
            uploader._generate_cover = mock.Mock(return_value=str(video.with_suffix(".jpg")))

            with mock.patch.object(
                uploading.AcfunUploader,
                "upload_video",
                side_effect=uploading.AcFunVerificationRequired(challenge_url),
            ):
                with self.assertRaises(uploading.AcFunVerificationRequired):
                    uploader.upload()

            self.assertEqual(uploader.verification_url, challenge_url)

    def test_acfun_success_persists_the_douga_receipt(self):
        with tempfile.TemporaryDirectory() as temp:
            video = pathlib.Path(temp) / "recording.mp4"
            video.write_bytes(b"recording")
            uploader = uploading.UploaderAcfun(
                file_path=str(video),
                room_url_key="room",
                room_name="Idol",
                time_str="20261123_120000",
                cookie_file="unused",
                expected_targets=["acfun"],
            )
            uploader._generate_cover = mock.Mock(return_value=str(video.with_suffix(".jpg")))

            with mock.patch.object(
                uploading.AcfunUploader,
                "upload_video",
                return_value=(True, {"ac_number": "123456"}),
            ):
                uploader.upload()

            self.assertEqual(uploader.remote_receipt, "ac123456")



    def test_empty_video_and_empty_cover_rejected(self):
        uploader = uploading.AcfunUploader.__new__(uploading.AcfunUploader)
        uploader.session = mock.Mock()
        uploader.qiniu_url = "fixture"
        uploader.session.post.return_value = FakeResponse({"info": {"token": "fixture"}})
        uploader.get_token = mock.Mock(return_value=(1, "fixture", 4))
        uploader.upload_chunk = mock.Mock()
        uploader.complete_upload = mock.Mock()
        with tempfile.TemporaryDirectory() as temp:
            empty_vid = pathlib.Path(temp) / "empty.mp4"
            empty_vid.write_bytes(b"")
            with self.assertRaisesRegex(ValueError, "empty"):
                uploader.create_douga(str(empty_vid), "title", 1, "cover.png")
            empty_cov = pathlib.Path(temp) / "empty.png"
            empty_cov.write_bytes(b"")
            with self.assertRaisesRegex(ValueError, "empty"):
                uploader.upload_cover(str(empty_cov))
        uploader.upload_chunk.assert_not_called()
        uploader.complete_upload.assert_not_called()

    def test_oversized_acfun_response_rejected(self):
        resp = FakeResponse(payload={"result": 0})
        resp.content = b"x" * (uploading.ACFUN_MAX_RESPONSE_BYTES + 1)
        with self.assertRaisesRegex(RuntimeError, "size limit"):
            uploading.AcfunUploader._parse_json_response(resp)
        self.assertTrue(resp.closed)


if __name__ == "__main__":
    logging.basicConfig(level=logging.CRITICAL)
    unittest.main()
