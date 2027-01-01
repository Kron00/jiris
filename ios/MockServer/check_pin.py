"""Run the app's URLSession client against a disposable local TLS recorder on macOS."""
import hashlib
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import ssl
import subprocess
import tempfile
import threading


class Probe(BaseHTTPRequestHandler):
    def do_GET(self):
        self.server.requests.append((self.path, self.headers.get('Authorization')))
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{}')

    def do_PUT(self):
        self.server.requests.append((self.path, self.headers.get('Authorization')))
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b'{"state":"home","at":"2027-01-01T00:00:00Z","seen_at":"2027-01-01T00:00:00Z"}')

    def log_message(self, *_):
        pass


def check():
    with tempfile.TemporaryDirectory() as directory:
        root = Path(directory)
        cert, key = root / 'test.pem', root / 'test.key'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-subj', '/CN=localhost', '-keyout', key, '-out', cert],
                       stderr=subprocess.DEVNULL, check=True)
        fingerprint = hashlib.sha256(ssl.PEM_cert_to_DER_cert(cert.read_text())).hexdigest()
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(cert, key)
        shared = Path(__file__).resolve().parents[1] / 'Shared'
        client = root / 'Check.swift'
        client.write_text('''
import Foundation
@main enum Check {
    static func main() async throws {
        let remote = API(server:URL(string:"https://jiris.example.com")!,token:"fixture")
        let host = "localhost:" + CommandLine.arguments[1]
        let mismatch = LocalAccess(addresses:[host],fingerprint:String(repeating:"0",count:64))
        let denied = await mismatch.direct(for:remote)
        precondition(denied == nil)
        let route = LocalAccess(addresses:[host],fingerprint:CommandLine.arguments[2])
        guard let local = await route.direct(for:remote) else { throw APIError("probe") }
        _ = try await local.send(Route<Empty>("me"))
        var session = Session(server: remote.server, token: "fixture", needsPassword: false, local: mismatch)
        let wrong = await HomeNetwork.check(session)
        precondition(!wrong)
        session.local = route
        let verified = await HomeNetwork.check(session)
        precondition(verified)
    }
}
''')
        subprocess.run(['xcrun', 'swiftc', '-swift-version', '6', '-parse-as-library',
                        shared / 'API.swift', shared / 'LocalAccess.swift', shared / 'Models.swift', shared / 'Identifiers.swift',
                        client, '-o', root / 'client'], check=True)
        with ThreadingHTTPServer(('localhost', 0), Probe) as server:
            server.socket = context.wrap_socket(server.socket, server_side=True)
            server.requests = []
            threading.Thread(target=server.serve_forever, daemon=True).start()
            try:
                subprocess.run([root / 'client', str(server.server_port), fingerprint], check=True, timeout=10)
                assert server.requests == [('/api/v1/health', None), ('/api/v1/me', 'Bearer fixture'),
                                           ('/api/v1/me/presence', 'Bearer fixture')], server.requests
            finally:
                server.shutdown()
        print('TLS pin check passed. Wrong leaf blocked, anonymous health probe, authorized request.')


if __name__ == '__main__':
    check()
