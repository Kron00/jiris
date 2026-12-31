import Foundation
import Observation
import UIKit
import UserNotifications

@MainActor @Observable final class Store {
    static let shared = Store()
    var session:Session? = {
        #if DEBUG && targetEnvironment(simulator)
        if ProcessInfo.processInfo.arguments.contains("-mock") { return nil }
        #endif
        return Vault.read()
    }()
    private var isolatedTest:Bool {
        #if DEBUG && targetEnvironment(simulator)
        return ProcessInfo.processInfo.arguments.contains("-mock")
        #else
        return false
        #endif
    }
    var user: User?
    var cameras: [Camera] = []
    var profiles: [Profile] = []
    var revision = 0
    var notice: String?
    var push: PushTarget?
    var selectedEvent: Event?
    var pendingEvent: String?
    var tab = 0
    var offline = false
    var busy = false
    var configured: URL? {
        #if DEBUG && targetEnvironment(simulator)
        if ProcessInfo.processInfo.arguments.contains("-mock") { return URL(string:"http://localhost:8799") }
        #endif
        guard let value = Bundle.main.object(forInfoDictionaryKey:"JIrisServer") as? String,
              let url = URL(string:value), url.host != nil else { return nil }
        #if DEBUG && targetEnvironment(simulator)
        if url.host == "localhost" { return url }
        #endif
        return url.scheme == "https" ? url : nil
    }
    var api: API {
        guard let session else { return API(server:URL(fileURLWithPath:"/")) }
        return API(server:session.server,token:session.token)
    }
    var admin: Bool { user?.role.manages == true }
    var controls: Bool { user?.role.controls == true }
    func camera(_ id: String) -> Camera? { cameras.first { $0.id == id } }
    func explain(_ error: Error) {
        if error is CancellationError || (error as? URLError)?.code == .cancelled { return }
        if let failure = error as? APIError {
            if failure.status == 401 && session != nil { clear(); notice = L.expired; return }
            notice = L.failure(failure)
        } else { notice = L.network }
    }
    func perform(_ work: @MainActor () async throws -> Void) async {
        do { try await work() } catch { explain(error) }
    }
    func signIn(server:URL, username:String? = nil, password:String? = nil, code:String? = nil) async {
        guard !busy, session == nil else { return }
        busy = true; defer { busy = false }
        await perform {
            let input = SignIn(username:username,password:password,code:code,deviceName:UIDevice.current.model,push:push)
            let grant = try await API(server:server).send(.signIn(input))
            let value = Session(server:server,token:grant.token,needsPassword:code != nil)
            if !isolatedTest { try Vault.save(value) }
            session = value
        }
    }
    func pair(_ url:URL) async {
        guard let invitation = PairLink(url) else { notice = L.invalidLink; return }
        var server = invitation.server
        #if DEBUG && targetEnvironment(simulator)
        if server.host == "localhost", configured?.host == "localhost", let configured { server = configured }
        #endif
        await signIn(server:server,code:invitation.code)
    }
    func password(_ value: Password) async throws {
        guard var saved = session else { return }
        _ = try await api.send(.password(value))
        saved.needsPassword = false
        if !isolatedTest { try Vault.save(saved) }
        session = saved
    }
    func clear() {
        if !isolatedTest { Vault.clear() }
        Task { await MediaTokens.shared.reset() }
        session = nil; cameras = []; profiles = []; user = nil; tab = 0
        selectedEvent = nil; pendingEvent = nil; offline = false
    }
    func logout() async {
        let client = api
        clear()
        _ = try? await client.send(.post("logout"))
    }
    func reload() async throws {
        let client = api
        let me = try await client.send(Route<User>("me"))
        guard client == api, !Task.isCancelled else { return }
        user = me
        if !me.role.manages { profiles = []; if tab == 3 { tab = 0 } }
        let list = try await client.send(Route<[Camera]>("cameras"))
        guard client == api, !Task.isCancelled else { return }
        cameras = list
        offline = false
        revision += 1
        if me.role.manages {
            let modes = try await client.send(Route<[Profile]>("profiles"))
            if client == api, admin { profiles = modes }
        }
    }
    func listen() async {
        guard let session, !session.needsPassword else { return }
        let client = api
        while !Task.isCancelled && client == api {
            do {
                try await reload()
                var request = try client.request(client.url("stream"))
                request.setValue("text/event-stream",forHTTPHeaderField:"Accept")
                let (bytes,response) = try await API.network.bytes(for:request)
                _ = try API.validate(response)
                var event = ""
                for try await line in bytes.lines {
                    try Task.checkCancellation()
                    guard api == client else { return }
                    if line.hasPrefix("event:") { event = line.dropFirst(6).trimmingCharacters(in:.whitespaces) }
                    if line.hasPrefix("data:") {
                        if event.hasPrefix("event.") || event.hasPrefix("system.") || event.hasPrefix("update.") {
                            revision += 1
                        } else { try await reload() }
                    }
                }
            } catch {
                guard !Task.isCancelled, api == client else { return }
                if (error as? APIError)?.status == 401 { explain(error); return }
                offline = true
            }
            try? await Task.sleep(for:.seconds(3))
        }
    }
    func openEvent() async {
        guard user != nil, let id = pendingEvent, id.isIdentifier else { return }
        pendingEvent = nil
        await perform {
            let event = try await api.send(Route<Event>("events/\(id)"))
            tab = 1; selectedEvent = event
        }
    }
}
final class AppDelegate: NSObject, UIApplicationDelegate, UNUserNotificationCenterDelegate {
    func application(_ application:UIApplication,didFinishLaunchingWithOptions options:[UIApplication.LaunchOptionsKey:Any]? = nil) -> Bool {
        UNUserNotificationCenter.current().delegate = self
        application.registerForRemoteNotifications()
        return true
    }
    func application(_ application:UIApplication,didRegisterForRemoteNotificationsWithDeviceToken deviceToken:Data) {
        Store.shared.push = PushTarget(token:deviceToken.map { String(format:"%02x",$0) }.joined())
    }
    nonisolated func userNotificationCenter(_ center:UNUserNotificationCenter,didReceive response:UNNotificationResponse) async {
        guard let id = response.notification.request.content.userInfo["event_id"] as? String else { return }
        await MainActor.run { Store.shared.pendingEvent = id }
    }
    nonisolated func userNotificationCenter(_ center:UNUserNotificationCenter,willPresent notification:UNNotification) async -> UNNotificationPresentationOptions { [.banner,.sound] }
}
