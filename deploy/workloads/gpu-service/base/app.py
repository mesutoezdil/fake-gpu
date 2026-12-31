"""An HTTP service that keeps a GPU occupied the way an inference server does.

It holds MODEL_GIB of device memory for as long as it lives, through the
mock's libfakehip.so, and its GPU is busy while a request runs. No model is
loaded and nothing is computed.

    GET /                 which GPU it holds and how much memory is reserved
    GET /work?seconds=30  the same, after keeping the GPU busy that long
"""
import ctypes
import glob
import json
import os
import signal
import socket
import sys
import time
import urllib.parse
import urllib.request
import uuid
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

API = os.environ['FAKE_GPU_API']
LIBRARY = '/var/lib/fake-gpu/driver/usr/lib64/libfakehip.so'
STATUS = {'pod': socket.gethostname()}


def find_gpu():
    """The one GPU this container was given, by its render node."""
    nodes = glob.glob('/dev/dri/renderD*')
    if len(nodes) != 1 or not os.path.exists('/dev/kfd'):
        sys.exit(f'expected /dev/kfd and one render node, found {nodes}')
    STATUS['device'] = nodes[0]
    # The mock numbers its render nodes from 128, in the order of its GPUs.
    return int(nodes[0].removeprefix('/dev/dri/renderD')) - 128


def reserve(gpu, gib):
    """Hold device memory until the process ends."""
    if not os.path.exists(LIBRARY):
        STATUS['reserved_gib'] = 0
        return
    # With this the library offers only the container's own cards. The NRI plugin
    # sets it too, where that runs.
    os.environ['FAKE_GPU'] = '1'
    hip = ctypes.CDLL(LIBRARY)
    error = hip.hipMalloc(ctypes.byref(ctypes.c_void_p()), ctypes.c_size_t(gib << 30))
    if error:
        sys.exit(f'hipMalloc of {gib} GiB on GPU {gpu} failed with error {error}')
    STATUS['reserved_gib'] = gib


def work(gpu, seconds):
    """Report load on the GPU for this long, as one lease of its own."""
    lease = f'gpu={gpu}&lease={uuid.uuid4()}'
    post(f'/api/workloads/start?{lease}&util=90&mem=0')
    try:
        time.sleep(seconds)
    finally:
        post(f'/api/workloads/idle?{lease}')


def post(path):
    with urllib.request.urlopen(API + path, data=b'', timeout=10) as response:
        response.read()


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        url = urllib.parse.urlsplit(self.path)
        reply = dict(STATUS)
        try:
            if url.path == '/work':
                seconds = float(urllib.parse.parse_qs(url.query).get('seconds', ['1'])[0])
                if not 0 < seconds <= 300:
                    raise ValueError('seconds must be above 0 and at most 300')
                work(self.server.gpu, seconds)
                reply['busy_seconds'] = seconds
            elif url.path != '/':
                return self.send_error(404)
        except ValueError as error:
            return self.send_error(400, str(error))
        except OSError as error:
            return self.send_error(502, f'mock API: {error}')
        body = json.dumps(reply).encode() + b'\n'
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        if self.path != '/':  # not the readiness probe
            super().log_message(*args)


def main():
    signal.signal(signal.SIGTERM, lambda *_: sys.exit())
    server = ThreadingHTTPServer(('', 8000), Handler)
    server.gpu = find_gpu()
    reserve(server.gpu, int(os.environ['MODEL_GIB']))
    print('serving', json.dumps(STATUS))
    server.serve_forever()


if __name__ == '__main__':
    main()
