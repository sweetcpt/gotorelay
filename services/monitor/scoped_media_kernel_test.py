#!/usr/bin/env python3
"""Explicit Linux-only kernel isolation gate with real offline SDK fixture.

Run with the pinned dedicated venv Python, --bwrap /usr/bin/bwrap.
Does not silently skip if the requested namespace cannot be constructed.
"""
import argparse
import os
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import threading
from types import SimpleNamespace

from scoped_media import sandbox_command

def main():
    p=argparse.ArgumentParser()
    p.add_argument("--bwrap",required=True)
    args=p.parse_args()
    if sys.platform!="linux":
        raise SystemExit("Linux kernel gate requires Linux; Windows production capabilities stay disabled")
    here=Path(__file__).resolve().parent
    production_probe=subprocess.run(
        [sys.executable,"-I","-B",str(here/"scoped_media.py"),"probe","--bwrap",args.bwrap],
        stdin=subprocess.DEVNULL,stdout=subprocess.PIPE,stderr=subprocess.PIPE,timeout=30,check=False)
    if production_probe.returncode:
        diagnostic=(production_probe.stderr or production_probe.stdout).decode("utf-8",errors="replace").strip()
        if not diagnostic:
            probe_args=SimpleNamespace(bwrap=args.bwrap,platform="probe",limit=64<<20,
                                       proxy_socket="",url="",timeout=30,sleep_min=30,sleep_max=60)
            probe=subprocess.run(sandbox_command(probe_args,None),stdin=subprocess.DEVNULL,
                                 stdout=subprocess.PIPE,stderr=subprocess.PIPE,timeout=30,check=False)
            diagnostic=(probe.stderr or probe.stdout).decode("utf-8",errors="replace").strip()
        raise RuntimeError("production scoped-media probe failed with exit %d: %s" %
                           (production_probe.returncode,diagnostic[-2048:] or "no diagnostic output"))
    with tempfile.TemporaryDirectory(prefix="gr-kernel-fixture-") as tmp:
        root=Path(tmp)
        secret=root/"host-only-sentinel"
        secret.write_text("synthetic host-only file")
        with socket.socket(socket.AF_INET,socket.SOCK_STREAM) as host, socket.socket(socket.AF_UNIX,socket.SOCK_STREAM) as proxy:
            host.bind(("127.0.0.1",0));host.listen(1)
            host_port=host.getsockname()[1]
            proxy_path=root/"proxy.sock";proxy.bind(str(proxy_path));proxy.listen(1);proxy.settimeout(30)
            observed=[]
            def serve_proxy():
                conn,_=proxy.accept()
                with conn:
                    observed.append(conn.recv(256))
                    conn.sendall(b"fixture-ok")
            thread=threading.Thread(target=serve_proxy,daemon=True);thread.start()
            script=root/"kernel_guest.py"
            script.write_text(
                "import os,socket,sys,unittest\n"
                "assert {n for _,n in socket.if_nameindex()}=={'lo'}\n"
                "assert not os.path.exists("+repr(str(secret)) +")\n"
                "assert 'GOTORELAY_PYTHON_MONITOR_KEY' not in os.environ\n"
                "try:\n"
                " c=socket.create_connection(('127.0.0.1',"+str(host_port)+"),timeout=1)\n"
                "except OSError: pass\n"
                "else: c.close(); raise AssertionError('host loopback reachable')\n"
                "with socket.socket(socket.AF_UNIX,socket.SOCK_STREAM) as s:\n"
                " s.connect('/proxy.sock');s.sendall(b'fixture-connect');assert s.recv(256)==b'fixture-ok'\n"
                "sys.path.insert(0,'/input')\n"
                "suite=unittest.defaultTestLoader.loadTestsFromName('test_scoped_media')\n"
                "result=unittest.TextTestRunner(verbosity=2).run(suite)\n"
                "sys.exit(not result.wasSuccessful())\n",encoding="utf-8")
            cmd=sandbox_command(SimpleNamespace(bwrap=args.bwrap,platform="x",limit=64<<20,proxy_socket=str(proxy_path),url="https://x.com/fixture/status/123",timeout=60,sleep_min=30,sleep_max=60),None)
            idx=cmd.index("--")
            mounts=[]
            for name in ("scoped_media.py","scoped_media_guest.py","scoped_media_fixture_data.py","test_scoped_media.py"):
                mounts += ["--ro-bind",str(here/name),"/input/"+name]
            mounts += ["--ro-bind",str(script),"/input/kernel_guest.py"]
            cmd=cmd[:idx]+mounts+["--",sys.executable,"-I","-B","/input/kernel_guest.py"]
            env={"PATH":"/usr/bin:/bin","LANG":"C.UTF-8","GOTORELAY_PYTHON_MONITOR_KEY":"synthetic-never-mount"}
            subprocess.run(cmd,env=env,check=True,timeout=120)
            thread.join(5)
            if observed!=[b"fixture-connect"]:
                raise RuntimeError("private Unix relay not observed")
            print("KERNEL ISOLATION PASS: no host loopback or host file/env, private Unix socket and real SDK fixture")

if __name__=="__main__":main()
