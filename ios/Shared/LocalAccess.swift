import CryptoKit
import Foundation
import Security

struct LocalAccess: Codable, Equatable {
    let addresses: [String]
    let fingerprint: String
    var remote: String?

    // Only a response received over the paired, pinned connection may
    // promote that session to the recorder's public HTTPS origin.
    func publicSession(for paired: Session) -> Session? {
        guard let pin = paired.fingerprint, Self.valid(pin),
            pin.lowercased() == fingerprint.lowercased(),
            let name = remote, name.utf8.count <= 253, name.contains("."),
            name.split(separator: ".", omittingEmptySubsequences: false).allSatisfy({ label in
                (1...63).contains(label.utf8.count) && label.first != "-" && label.last != "-"
                    && label.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-") }
            }), let server = API.address("https://" + name)
        else { return nil }
        return Session(server: server, token: paired.token, needsPassword: paired.needsPassword, local: self, tokenID: paired.tokenID)
    }

    static func valid(_ value: String) -> Bool {
        value.utf8.count == 64 && value.allSatisfy { $0.isASCII && $0.isHexDigit }
    }

    private enum ProbeResult {
        case timeout
        case tested(API?)
    }
    // No authorization on discovery probes. The winning session continues to
    // validate the leaf on every new TLS connection, even after a network change.
    func direct(for remote: API) async -> API? {
        guard Self.valid(fingerprint) else { return nil }
        return await withTaskGroup(of: ProbeResult.self) { group in
            for address in addresses.prefix(16) {
                guard let url = API.address("https://" + address) else { continue }
                group.addTask {
                    let client = API(
                        server: url, token: remote.token, fingerprint: fingerprint, publicServer: remote.server)
                    return .tested(await client.probe() ? client : nil)
                }
            }
            guard !addresses.isEmpty else { return nil }
            group.addTask {
                try? await Task.sleep(for: .seconds(1))
                return .timeout
            }
            defer { group.cancelAll() }
            for await result in group {
                switch result {
                case .timeout: return nil
                case .tested(let client): if let client { return client }
                }
            }
            return nil
        }
    }
}

final class PinnedTransport: Sendable {
    let session: URLSession
    let fingerprint: String
    init(_ fingerprint: String) {
        self.fingerprint = fingerprint.lowercased()
        let config = URLSessionConfiguration.ephemeral
        config.urlCache = nil
        config.httpShouldSetCookies = false
        config.httpMaximumConnectionsPerHost = 24
        session = URLSession(
            configuration: config, delegate: NoRedirect(pin: self.fingerprint), delegateQueue: nil)
    }
    deinit { session.finishTasksAndInvalidate() }
}

final class NoRedirect: NSObject, URLSessionTaskDelegate {
    let pin: String?
    init(pin: String? = nil) { self.pin = pin }
    func urlSession(
        _ session: URLSession, task: URLSessionTask, willPerformHTTPRedirection response: HTTPURLResponse,
        newRequest request: URLRequest, completionHandler: @escaping @Sendable (URLRequest?) -> Void
    ) { completionHandler(nil) }

    func urlSession(
        _ session: URLSession, didReceive challenge: URLAuthenticationChallenge,
        completionHandler: @escaping @Sendable (URLSession.AuthChallengeDisposition, URLCredential?) -> Void
    ) {
        guard let pin else {
            completionHandler(.performDefaultHandling, nil)
            return
        }
        guard challenge.protectionSpace.authenticationMethod == NSURLAuthenticationMethodServerTrust,
            let trust = challenge.protectionSpace.serverTrust,
            let leaf = (SecTrustCopyCertificateChain(trust) as? [SecCertificate])?.first,
            Self.matches(SecCertificateCopyData(leaf) as Data, pin: pin)
        else {
            completionHandler(.cancelAuthenticationChallenge, nil)
            return
        }
        completionHandler(.useCredential, URLCredential(trust: trust))
    }
    static func matches(_ data: Data, pin: String) -> Bool {
        SHA256.hash(data: data).map { String(format: "%02x", $0) }.joined() == pin.lowercased()
    }
}
