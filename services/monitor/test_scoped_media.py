"""Offline real extractor and downloader fixtures. No platform account or network."""
import base64
import contextlib
import copy
import http.server
import io
import os
from pathlib import Path
import socket
import struct
import sys
import tarfile
import tempfile
import threading
import unittest
from unittest.mock import patch
import urllib.parse
import zlib

import requests
_MISSING_DEP = None
try:
    from gallery_dl import config, job
    from gallery_dl.extractor import twitter, instagram
    from yt_dlp import YoutubeDL
except ImportError as exc:
    _MISSING_DEP = exc

from scoped_media_fixture_data import MP4
from scoped_media import sanitize_cookie, unpack
from scoped_media_guest import build_command, classify, safe_tar

def make_png():
    def chunk(kind, data):
        return struct.pack(">I", len(data)) + kind + data + struct.pack(">I", zlib.crc32(kind + data))
    return (b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", 2, 2, 8, 2, 0, 0, 0))
            + chunk(b"IDAT", zlib.compress(b"\0"+b"\xff\0\0"*2+b"\0"+b"\xff\0\0"*2))
            + chunk(b"IEND", b""))

PNG = make_png()
class Media(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        body = MP4 if ".mp4" in self.path else PNG
        self.send_response(200)
        self.send_header("Content-Type", "video/mp4" if body is MP4 else "image/png")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)
    def log_message(self, *args):
        pass

@unittest.skipIf(_MISSING_DEP is not None, f"optional media dependency missing: {_MISSING_DEP}")
class ScopedMediaTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Media)
        cls.thread = threading.Thread(target=cls.server.serve_forever, daemon=True)
        cls.thread.start()
        cls.base = "http://127.0.0.1:%d" % cls.server.server_port
    @classmethod
    def tearDownClass(cls):
        cls.server.shutdown()
        cls.server.server_close()
        cls.thread.join()
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="gr-extractor-test-")
        self.root = Path(self.tmp.name)
        config.clear()
        self.addCleanup(config.clear)
        self.addCleanup(self.tmp.cleanup)
        # Prevent any unexpected SDK networking, including DNS lookup, even on Windows.
        connect = socket.socket.connect
        def local_only(sock, address):
            if not isinstance(address, tuple) or address[0] != "127.0.0.1" or address[1] != self.server.server_port:
                raise AssertionError("offline fixture attempted external connection")
            return connect(sock, address)
        self.addCleanup(patch.stopall)
        patch.object(socket.socket, "connect", local_only).start()
        getaddrinfo = socket.getaddrinfo
        def local_dns(host, *args, **kwargs):
            if host not in ("127.0.0.1", "localhost", "::1", None):
                raise AssertionError("offline fixture attempted external DNS")
            return getaddrinfo(host, *args, **kwargs)
        patch.object(socket, "getaddrinfo", local_dns).start()

        for k in ("HTTP_PROXY","HTTPS_PROXY","ALL_PROXY","http_proxy","https_proxy","all_proxy"):
            patch.dict(os.environ, {k:""}).start()
        patch.dict(os.environ, {"NO_PROXY":"*","no_proxy":"*"}).start()
    def gallery(self, url, name):
        config.clear()
        config.set(("extractor",), "base-directory", str(self.root / name))
        config.set(("extractor",), "directory", [])
        config.set(("extractor",), "filename", "{media_id}_{num}.{extension}" if name.startswith("ig") else "{tweet_id}_{num}.{extension}")
        config.set(("extractor",), "retries", 0)
        config.set(("extractor","instagram"), "videos", "merged")
        config.set(("extractor","instagram"), "warn-videos", False)
        config.set(("extractor","twitter"), "image-size", "orig")
        config.set(("extractor","twitter"), "videos", True)
        config.set(("extractor","twitter"), "articles", False)
        config.set(("extractor","twitter"), "cards", False)
        j = job.DownloadJob(url)
        status = j.run()
        self.assertEqual(status or j.status, 0)
        files = sorted(p.read_bytes() for p in (self.root/name).rglob("*") if p.is_file())
        return files
    def test_x_image_video_real_gallery_job(self):
        owner={"id_str":"123","screen_name":"fixture","name":"Fixture",
               "created_at":"Tue Nov 24 00:00:00 +0000 2020","location":"","verified":False,"protected":False,
               "profile_image_url_https":"","description":""}
        photo={"type":"photo","media_url_https":self.base+"/image.png","original_info":{"width":2,"height":2}}
        video={"type":"video","video_info":{"variants":[{"url":self.base+"/video.mp4","bitrate":1000}]},"original_info":{"width":16,"height":16}}
        tweet={"id_str":"1234567890123456789","user":owner,"lang":"en","entities":{},
               "extended_entities":{"media":[photo,video]}}
        with patch.object(twitter.TwitterTweetExtractor,"login",lambda self:None), patch.object(twitter.TwitterTweetExtractor,"tweets",lambda self:[copy.deepcopy(tweet)]):
            self.assertEqual(self.gallery("https://x.com/fixture/status/1234567890123456789","x"), sorted([PNG,MP4]))
    def ig_item(self, pk, video=False):
        item={"pk":str(pk),"code":"Fixture"+str(pk),"taken_at":1700000000,"media_type":2 if video else 1,
              "image_versions2":{"candidates":[{"url":self.base+"/image.png","width":2,"height":2}]}}
        if video:
            item["video_versions"]=[{"url":self.base+"/video.mp4","width":16,"height":16,"type":101}]
        return item
    def test_ig_carousel_and_reel_real_gallery_job(self):
        post={"pk":"123","code":"Fixture123","caption":None,"user":{"pk":"1","username":"fixture","full_name":"Fixture"},"taken_at":1700000000,
              "carousel_media":[self.ig_item(124),self.ig_item(125,True)]}
        with patch.object(instagram.InstagramPostExtractor,"login",lambda self:None), patch.object(instagram.InstagramPostExtractor,"posts",lambda self:[copy.deepcopy(post)]):
            self.assertEqual(self.gallery("https://www.instagram.com/p/Fixture123/","igpost"),sorted([PNG,MP4]))
        reel={**self.ig_item(126,True),"caption":None,"user":post["user"]}
        with patch.object(instagram.InstagramPostExtractor,"login",lambda self:None), patch.object(instagram.InstagramPostExtractor,"posts",lambda self:[copy.deepcopy(reel)]):
            self.assertEqual(self.gallery("https://www.instagram.com/reel/Fixture126/","igreel"),[MP4])
    def test_ig_story_real_gallery_job(self):
        # gallery-dl 1.32.22 reads reel["seen"] directly as an int timestamp
        # (0 when unseen). Verify valid int timestamps extract cleanly, and
        # document the upstream failure boundary when "seen" is None or omitted
        # so future gallery-dl upgrades immediately surface any contract change.
        for label, seen_val in (("seen_zero", 0), ("seen_ts", 1700001000)):
            with self.subTest(label=label):
                reel={"id":"1","user":{"pk":"1","username":"fixture","full_name":"Fixture"},"expiring_at":1700003600,"taken_at":1700000000,"seen":seen_val,"items":[self.ig_item(127)]}
                with patch.object(instagram.InstagramStoriesExtractor,"login",lambda self:None), patch.object(instagram.InstagramStoriesExtractor,"posts",lambda self:[copy.deepcopy(reel)]):
                    self.assertEqual(self.gallery("https://www.instagram.com/stories/fixture/127/",f"igstory_{label}"),[PNG])
        _omit = object()
        for label, seen_val in (("seen_none", None), ("seen_missing", _omit)):
            with self.subTest(label=label):
                reel={"id":"1","user":{"pk":"1","username":"fixture","full_name":"Fixture"},"expiring_at":1700003600,"taken_at":1700000000,"items":[self.ig_item(127)]}
                if seen_val is not _omit:
                    reel["seen"] = seen_val
                config.clear()
                config.set(("extractor",), "base-directory", str(self.root / f"igstory_{label}"))
                config.set(("extractor",), "directory", [])
                config.set(("extractor",), "filename", "{media_id}_{num}.{extension}")
                config.set(("extractor",), "retries", 0)
                config.set(("extractor","instagram"), "videos", "merged")
                config.set(("extractor","instagram"), "warn-videos", False)
                with patch.object(instagram.InstagramStoriesExtractor,"login",lambda self:None), patch.object(instagram.InstagramStoriesExtractor,"posts",lambda self:[copy.deepcopy(reel)]):
                    j = job.DownloadJob("https://www.instagram.com/stories/fixture/127/")
                    status = j.run()
                    self.assertNotEqual(status or j.status, 0)
                    self.assertEqual(list((self.root / f"igstory_{label}").rglob("*")), [])
    def test_youtube_bilibili_real_ytdlp_download(self):
        # Synthetic upstream extractor result; actual yt-dlp format selection and HTTP
        # downloader, not a fake CLI that writes files. Loopback media transport is
        # deliberately substituted in this test only; production HTTPS-only proxy tested in Go.
        for platform,identity in (("youtube","abcdefghijk"),("bilibili","BV1xx411c7mD")):
            output=self.root/(platform+".mp4")
            opts={"outtmpl":str(output),"quiet":True,"noprogress":True,"proxy":"",
                  "format":"best[ext=mp4][protocol=https]","fixup":"never","retries":0}
            info={"id":identity,"title":"synthetic","extractor":platform,"extractor_key":platform,
                  "formats":[{"url":self.base+"/video.mp4","format_id":"progressive","ext":"mp4","protocol":"https","vcodec":"avc1","acodec":"mp4a","height":16,"width":16,"filesize":len(MP4)}]}
            with YoutubeDL(opts) as ydl:
                ydl.process_ie_result(info,download=True)
            self.assertEqual(output.read_bytes(),MP4)
    def test_scoped_cookie_tar_and_classification(self):
        src=self.root/"input.cookies"; target=self.root/"filtered.cookies"
        src.write_text(".instagram.com\tTRUE\t/\tTRUE\t2000000000\tsessionid\tfixture\n.evil.test\tTRUE\t/\tTRUE\t2000000000\tsecret\tfixture\n")
        sanitize_cookie(src,"instagram",target)
        self.assertIn("sessionid",target.read_text())
        self.assertNotIn("evil.test",target.read_text())
        self.assertEqual(classify("HTTP Error 429",1),21)
        self.assertEqual(classify("HTTP Error 403",1),30)
        self.assertEqual(classify("challenge_required",1),22)
        self.assertEqual(classify("GraphQL schema invalid",1),23)
        self.assertEqual(classify("media 40312345",0),0)
        d=self.root/"media";d.mkdir()
        (d/"one.png").write_bytes(PNG);(d/"two.mp4").write_bytes(MP4)
        stream=io.BytesIO()
        self.assertEqual(safe_tar(d,stream,100000),0)
        stream.seek(0);out=self.root/"out";unpack(stream,out,100000)
        self.assertEqual(sorted(p.read_bytes() for p in out.iterdir()),sorted([PNG,MP4]))
        bad=io.BytesIO()
        with tarfile.open(fileobj=bad,mode="w") as tar:
            member=tarfile.TarInfo("../escaped");member.size=1;tar.addfile(member,io.BytesIO(b"x"))
        bad.seek(0)
        with self.assertRaises(ValueError):
            unpack(bad,self.root/"bad",10000)
        self.assertFalse((self.root/"escaped").exists())
    def test_fixed_command_arguments(self):
        for platform,url in (("x","https://x.com/fixture/status/123"),("instagram","https://www.instagram.com/p/fixture/"),
                             ("youtube","https://www.youtube.com/watch?v=abcdefghijk"),("bilibili","https://www.bilibili.com/video/BV1xx411c7mD")):
            args=build_command(platform,url,"http://127.0.0.1:1234",64<<20,30,60,True)
            self.assertEqual(args[-2:],["--",url])
            self.assertIn("/tmp/selected.cookies",args)
            self.assertIn("--proxy",args)
            self.assertIn("--config-ignore" if platform in ("x","instagram") else "--no-plugin-dirs",args)

if __name__=="__main__":
    unittest.main()
