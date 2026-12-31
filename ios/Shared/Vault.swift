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
    static func read() -> Session? {
        var query = key
        query[kSecReturnData as String] = true
        var item: CFTypeRef?
        guard SecItemCopyMatching(query as CFDictionary, &item) == errSecSuccess, let data = item as? Data else {
            return nil
        }
        return try? JSONDecoder().decode(Session.self, from: data)
    }
    static func save(_ session: Session) throws {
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
    static func clear() { SecItemDelete(key as CFDictionary) }
}
