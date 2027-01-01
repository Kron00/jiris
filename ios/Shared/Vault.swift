import Foundation
import Security

enum Vault {
    private static var key: [String: Any] {
        var result: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: "JIris", kSecAttrAccount as String: "session",
        ]
        #if !targetEnvironment(simulator)
            result[kSecAttrAccessGroup as String] = Bundle.main.object(forInfoDictionaryKey: "SessionGroup")
        #endif
        return result
    }
    private static func read<T: Decodable>(_ type: T.Type, from key: [String: Any]) -> T? {
        var query = key
        query[kSecReturnData as String] = true
        var item: CFTypeRef?
        guard SecItemCopyMatching(query as CFDictionary, &item) == errSecSuccess, let data = item as? Data else {
            return nil
        }
        return try? JSONDecoder().decode(type, from: data)
    }
    static func read() -> Session? { read(Session.self, from: key) }
    @concurrent static func readAsync() async -> Session? { read() }
    static func save(_ session: Session) throws { try save(session, to: key) }
    private static func save(_ session: some Encodable, to key: [String: Any]) throws {
        let fields: [String: Any] = [
            kSecValueData as String: try JSONEncoder().encode(session),
            kSecAttrAccessible as String: kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly,
        ]
        var status = SecItemUpdate(key as CFDictionary, fields as CFDictionary)
        if status == errSecItemNotFound {
            status = SecItemAdd(key.merging(fields) { _, v in v } as CFDictionary, nil)
        }
        guard status == errSecSuccess else { throw APIError("keychain") }
    }
    private static func pendingKey(_ account: String) -> [String: Any] {
        var query = key
        query[kSecAttrAccount as String] = account
        return query
    }
    static func pending(account: String = "pending-logouts") -> [PendingLogout] {
        read([PendingLogout].self, from: pendingKey(account)) ?? []
    }
    @concurrent static func pendingAsync(account: String = "pending-logouts") async -> [PendingLogout] {
        pending(account: account)
    }
    static func savePending(_ items: [PendingLogout], account: String = "pending-logouts") throws {
        let query = pendingKey(account)
        if items.isEmpty {
            let status = SecItemDelete(query as CFDictionary)
            guard status == errSecSuccess || status == errSecItemNotFound else { throw APIError("keychain") }
        } else {
            try save(items, to: query)
        }
    }
    static func clear() { SecItemDelete(key as CFDictionary) }
}

// A local-only recorder's address includes its TLS identity. Never fall back
// to ordinary HTTPS for a token issued on a pinned connection.
struct PendingLogout: Codable, Equatable {
    let server: URL
    let fingerprint: String?
    let token: String

    init(_ session: Session) {
        server = session.server
        fingerprint = session.fingerprint
        token = session.token
    }

    func finish(via current: API? = nil, using send: (API) async throws -> Void = { client in
        _ = try await client.send(.post("logout"))
    }) async -> Bool {
        do {
            try await send(current ?? API(server: server, token: token, fingerprint: fingerprint))
            return true
        } catch {
            return (error as? APIError)?.status == 401
        }
    }
}
