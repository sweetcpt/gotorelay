#!/usr/bin/env python3

import logging
import os
import threading
import shutil
from urllib.parse import urlsplit

import ffmpeg

from .showroom_api import ShowroomApiClient
from .media_lock import acquire_source_lock, release_source_lock
from .uploading import UploaderAcfun, UploaderBili, UploaderWebDav


def _safe_url_label(raw_url):
    try:
        parsed = urlsplit(str(raw_url))
        return parsed.hostname or "<unknown>"
    except Exception:
        return "<unknown>"


class Recorder:
    def __init__(self, room_url_key, live_info, uploader_queue, config, api_client=None):
        self.room_url_key = room_url_key
        self.live_info = live_info
        self.room_name = live_info["room_name"]
        self.room_id = live_info["room_id"]
        self.uploader_queue = uploader_queue
        self.config = config
        self.api_client = api_client or ShowroomApiClient()
        self.is_recording = False
        self._thread = None
        self._stop_event = threading.Event()
        self.ffmpeg_proc = None
        self.output = ""
        self.completed_successfully = False
        self.upload_to_bilibili = False
        self.upload_to_acfun = False
        self.time_str = ""
        self._source_lock = None
        self.last_skip_reason = ""

    def start(self):
        if self._thread and self._thread.is_alive():
            return

        self._thread = threading.Thread(
            target=self.record,
            name=f"recorder-{self.room_url_key}",
            daemon=True,
        )
        self._thread.start()

    def join(self, timeout=None):
        if self._thread:
            self._thread.join(timeout=timeout)

    def quit(self):
        self._stop_event.set()
        if self.ffmpeg_proc and self.ffmpeg_proc.poll() is None:
            try:
                self.ffmpeg_proc.stdin.write(b"q")
                self.ffmpeg_proc.stdin.flush()
            except Exception:
                pass

    def enable_uploader_bili(self):
        self.upload_to_bilibili = True

    def enable_uploader_acfun(self):
        self.upload_to_acfun = True

    def record(self):
        self.is_recording = True
        self.completed_successfully = False
        logging.info("%s: is live, start recording video.", self.room_url_key)
        try:
            os.makedirs("videos", exist_ok=True)
            result = self.download(output_dir="videos")
            self.completed_successfully = result is not False
        except Exception as exc:
            if not self._stop_event.is_set():
                logging.error("%s: record video error: %s", self.room_url_key, exc)
        finally:
            self.is_recording = False
            try:
                if self.completed_successfully:
                    self._download_finish()
                else:
                    self._discard_failed_output()
            finally:
                release_source_lock(self._source_lock)
                self._source_lock = None
            logging.info("%s: record video finished.", self.room_url_key)

    def _discard_failed_output(self):
        if not self.output or not os.path.exists(self.output):
            return
        try:
            size = os.path.getsize(self.output)
        except OSError:
            size = 0
        if size > 0:
            partial_dir = os.path.join(os.path.dirname(self.output) or ".", "partial")
            os.makedirs(partial_dir, exist_ok=True)
            partial_name = os.path.basename(self.output) + ".partial"
            for suffix in range(1000):
                candidate = partial_name if suffix == 0 else "%s.%s" % (partial_name, suffix)
                partial_path = os.path.join(partial_dir, candidate)
                try:
                    os.link(self.output, partial_path)
                except FileExistsError:
                    continue
                except OSError as exc:
                    logging.warning("%s: hard-link quarantine unavailable; preserving source: %s", self.room_url_key, exc)
                    try:
                        destination_fd = os.open(
                            partial_path,
                            os.O_CREAT | os.O_EXCL | os.O_WRONLY,
                            0o600,
                        )
                        try:
                            with open(self.output, "rb") as source, os.fdopen(destination_fd, "wb") as destination:
                                destination_fd = -1
                                shutil.copyfileobj(source, destination, 4 * 1024 * 1024)
                                destination.flush()
                                os.fsync(destination.fileno())
                        finally:
                            if destination_fd >= 0:
                                os.close(destination_fd)
                    except FileExistsError:
                        continue
                    except OSError as copy_exc:
                        logging.error("%s: failed to preserve partial recording; source retained: %s", self.room_url_key, copy_exc)
                        return
                try:
                    os.remove(self.output)
                except OSError as exc:
                    logging.warning("%s: partial copy retained; source also kept: %s", self.room_url_key, exc)
                logging.warning("%s: preserved partial recording %s", self.room_url_key, partial_path)
                return
            logging.error("%s: no unused partial filename available; source retained", self.room_url_key)
            return
        try:
            os.remove(self.output)
        except OSError as exc:
            logging.error("%s: failed recording cleanup %s: %s", self.room_url_key, self.output, exc)
        else:
            logging.warning("%s: removed incomplete recording %s", self.room_url_key, self.output)

    def download(self, output_dir="."):
        self.output = ""
        self.last_skip_reason = ""
        # Admission only: never stop an active recording or delete unconfirmed
        # media to make room.  Pending deliveries continue independently.
        minimum_free = getattr(self.config, "min_free_bytes", 2 * 1024 * 1024 * 1024)
        if type(minimum_free) is not int or minimum_free < 0:
            self.last_skip_reason = "invalid_disk_reserve"
            logging.error("%s: recording deferred: invalid disk reserve", self.room_url_key)
            return False
        try:
            free_bytes = shutil.disk_usage(output_dir).free
        except OSError:
            self.last_skip_reason = "disk_space_unavailable"
            logging.error("%s: recording deferred: disk space unavailable", self.room_url_key)
            return False
        if free_bytes < minimum_free:
            self.last_skip_reason = "insufficient_disk_space"
            logging.warning(
                "%s: recording deferred: free bytes %s below reserve %s",
                self.room_url_key, free_bytes, minimum_free,
            )
            return False
        stream_url = self.api_client.get_stream_url_by_roomid(self.room_id)
        logging.info("%s: stream host is %s.", self.room_url_key, _safe_url_label(stream_url))

        if self.config.best_quality:
            _, _, best_stream_url = self.api_client.get_max_bandwidth_stream(stream_url)
            stream_url = best_stream_url or stream_url
            logging.info("%s: max bandwidth stream host is %s.", self.room_url_key, _safe_url_label(stream_url))

        self.time_str = self.api_client.get_time_now().strftime("%Y%m%d_%H%M%S")
        output_path = os.path.join(output_dir, f"{self.room_url_key}_{self.time_str}.mp4")
        if os.path.exists(output_path):
            raise FileExistsError("recording output already exists; refusing to overwrite")
        self._source_lock = acquire_source_lock(output_path, exclusive=True, blocking=False)
        if self._source_lock is None:
            raise RuntimeError("recording output is locked")
        self.output = output_path

        try:
            self.ffmpeg_proc = (
                ffmpeg.input(stream_url, rw_timeout=str(90 * 1000 * 1000))
                .output(
                    self.output,
                    **{
                        "c:v": "copy",
                        "c:a": "copy",
                        "bsf:a": "aac_adtstoasc",
                        "loglevel": "error",
                    },
                )
                .overwrite_output()
                .run_async(pipe_stdin=True)
            )
            return_code = self.ffmpeg_proc.wait()
            if return_code != 0 and not self._stop_event.is_set():
                raise RuntimeError(f"ffmpeg exited with code {return_code}")
            if return_code != 0:
                return False
            return True
        except Exception:
            self.quit()
            raise

    def _download_finish(self):
        if not self.output or not os.path.exists(self.output):
            return

        logging.info("%s: video saved to %s.", self.room_url_key, self.output)
        expected_targets = []
        if self.upload_to_bilibili:
            expected_targets.append("bilibili")
        if self.upload_to_acfun:
            expected_targets.append("acfun")
        if self.config.webdav.upload:
            expected_targets.append("webdav")

        if self.upload_to_bilibili:
            self.uploader_queue.put(
                UploaderBili(
                    file_path=self.output,
                    room_url_key=self.room_url_key,
                    room_name=self.room_name,
                    time_str=self.time_str,
                    lines=self.config.biliup.line,
                    expected_targets=expected_targets,
                    backend=self.config.biliup.backend,
                )
            )

        if self.upload_to_acfun:
            self.uploader_queue.put(
                UploaderAcfun(
                    file_path=self.output,
                    room_url_key=self.room_url_key,
                    room_name=self.room_name,
                    time_str=self.time_str,
                    cookie_file=self.config.acfun.cookie_file,
                    expected_targets=expected_targets,
                )
            )

        if self.config.webdav.upload:
            uploader_webdav = UploaderWebDav(
                from_path=self.output,
                to_path=self.output,
                url=self.config.webdav.url,
                username=self.config.webdav.username,
                password=self.config.webdav.password,
                expected_targets=expected_targets,
            )
            self.uploader_queue.put(uploader_webdav)
