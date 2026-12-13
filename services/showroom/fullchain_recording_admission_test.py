"""Offline admission tests; no stream, uploader or external request is used."""
import datetime
import importlib.util
import json
from pathlib import Path
import sys
import tempfile
import types
import unittest
from unittest import mock

ROOT = Path(__file__).resolve().parent / "upstream" / "showroom_recorder"


def load_module(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    sys.modules[name] = module
    spec.loader.exec_module(module)
    return module


package = types.ModuleType("_fullchain_recording")
package.__path__ = [str(ROOT)]
services = types.ModuleType("_fullchain_recording.services")
services.__path__ = [str(ROOT / "services")]
api = types.ModuleType("_fullchain_recording.services.showroom_api")
api.ShowroomApiClient = mock.Mock()
locks = types.ModuleType("_fullchain_recording.services.media_lock")
locks.acquire_source_lock = mock.Mock(return_value=object())
locks.release_source_lock = mock.Mock()
uploading = types.ModuleType("_fullchain_recording.services.uploading")
for name in ("UploaderAcfun", "UploaderBili", "UploaderWebDav"):
    setattr(uploading, name, mock.Mock())
ffmpeg_stub = types.ModuleType("ffmpeg")
ffmpeg_stub.input = mock.Mock()
with mock.patch.dict(sys.modules, {
    "_fullchain_recording": package,
    "_fullchain_recording.services": services,
    api.__name__: api,
    locks.__name__: locks,
    uploading.__name__: uploading,
    "ffmpeg": ffmpeg_stub,
}):
    recording = load_module(
        "_fullchain_recording.services.recording", ROOT / "services" / "recording.py"
    )
config_module = load_module(
    "_fullchain_disk_config", ROOT / "utils" / "load_config.py"
)


class RecordingAdmissionTests(unittest.TestCase):
    def setUp(self):
        ffmpeg_stub.input.reset_mock()
        locks.acquire_source_lock.reset_mock()
        locks.release_source_lock.reset_mock()
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.api = mock.Mock()
        self.api.get_stream_url_by_roomid.return_value = "https://example.invalid/live"
        self.api.get_time_now.return_value = datetime.datetime(2026, 11, 3, 1, 2, 3)
        self.queue = mock.Mock()
        self.config = config_module.Config(best_quality=False, min_free_bytes=1024)
        self.recorder = recording.Recorder(
            "test_room", {"room_name": "test", "room_id": 1},
            self.queue, self.config, api_client=self.api,
        )

    def disk(self, free):
        return types.SimpleNamespace(total=8192, used=8192-free, free=free)

    def test_low_space_does_not_start_stream_or_delete_media(self):
        retained = Path(self.temp.name) / "unconfirmed.mp4"
        retained.write_bytes(b"media must survive")
        with mock.patch.object(recording.shutil, "disk_usage", return_value=self.disk(1023)):
            self.assertFalse(self.recorder.download(self.temp.name))
        self.assertEqual(self.recorder.last_skip_reason, "insufficient_disk_space")
        self.assertEqual(retained.read_bytes(), b"media must survive")
        self.api.get_stream_url_by_roomid.assert_not_called()
        ffmpeg_stub.input.assert_not_called()
        self.queue.put.assert_not_called()
        locks.acquire_source_lock.assert_not_called()

    def test_disk_status_error_fails_closed(self):
        with mock.patch.object(recording.shutil, "disk_usage", side_effect=OSError("private path")):
            self.assertFalse(self.recorder.download(self.temp.name))
        self.assertEqual(self.recorder.last_skip_reason, "disk_space_unavailable")
        self.api.get_stream_url_by_roomid.assert_not_called()
        ffmpeg_stub.input.assert_not_called()

    def test_invalid_runtime_config_fails_closed(self):
        self.config.min_free_bytes = True
        with mock.patch.object(recording.shutil, "disk_usage") as disk:
            self.assertFalse(self.recorder.download(self.temp.name))
        self.assertEqual(self.recorder.last_skip_reason, "invalid_disk_reserve")
        disk.assert_not_called()
        self.api.get_stream_url_by_roomid.assert_not_called()

    def test_exact_reserve_allows_start_and_never_stops_running_process(self):
        process = mock.Mock()
        process.wait.return_value = 0
        ffmpeg_stub.input.return_value.output.return_value.overwrite_output.return_value.run_async.return_value = process
        with mock.patch.object(recording.shutil, "disk_usage",
                               side_effect=[self.disk(1024), self.disk(0)]) as disk:
            self.assertTrue(self.recorder.download(self.temp.name))
        disk.assert_called_once_with(self.temp.name)
        process.wait.assert_called_once_with()
        process.stdin.write.assert_not_called()
        self.assertFalse(self.recorder._stop_event.is_set())
        self.assertEqual(self.recorder.last_skip_reason, "")

    def test_existing_recording_thread_is_not_restarted(self):
        self.recorder._thread = mock.Mock()
        self.recorder._thread.is_alive.return_value = True
        with mock.patch.object(recording.threading, "Thread") as thread:
            self.recorder.start()
        thread.assert_not_called()
        self.assertFalse(self.recorder._stop_event.is_set())

    def test_record_deferred_does_not_mark_success_or_enqueue_upload(self):
        self.recorder.enable_uploader_bili()
        with mock.patch.object(recording.os, "makedirs"), \
             mock.patch.object(recording.shutil, "disk_usage", return_value=self.disk(0)):
            self.recorder.record()
        self.assertFalse(self.recorder.is_recording)
        self.assertFalse(self.recorder.completed_successfully)
        self.assertEqual(self.recorder.output, "")
        self.queue.put.assert_not_called()
        locks.release_source_lock.assert_called_once_with(None)


class DiskConfigTests(unittest.TestCase):
    def test_default_template_and_runtime_match(self):
        expected = 2 * 1024 * 1024 * 1024
        self.assertEqual(config_module.CONFIG_TEMPLATE["min_free_bytes"], expected)
        self.assertEqual(config_module.Config().min_free_bytes, expected)
        self.assertEqual(config_module.Config.from_mapping({}).min_free_bytes, expected)

    def test_explicit_value_is_loaded_into_existing_config(self):
        with tempfile.TemporaryDirectory() as temp:
            target = Path(temp) / "config.json"
            target.write_text(json.dumps({"min_free_bytes": 4096}), encoding="utf-8")
            current = config_module.Config()
            with mock.patch.object(config_module.Path, "cwd", return_value=Path(temp)):
                self.assertIs(current.load_config("config.json"), current)
            self.assertEqual(current.min_free_bytes, 4096)

    def test_invalid_values_do_not_silently_disable_reserve(self):
        for value in (-1, True, False, "4096", 1.5, None):
            with self.subTest(value=value):
                with self.assertRaisesRegex(ValueError, "min_free_bytes"):
                    config_module.Config.from_mapping({"min_free_bytes": value})


if __name__ == "__main__":
    unittest.main()
