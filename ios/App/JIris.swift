import SwiftUI
import UserNotifications
import Vision
import VisionKit
import os

@main enum Entry {
    @MainActor static func main() {
        #if JIRIS_METRICS && targetEnvironment(simulator)
            Diagnostics.mark("entry")
        #endif
        // Start Keychain read, cached camera-list load, still decoding, and
        // live HTTP prewarm off the main thread before UIKit initializes.
        LaunchBootstrap.shared.start()
        JIrisApp.main()
    }
}
struct JIrisApp: App {
    #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
        init() {
            if Diagnostics.enabled {
                let ms = (Date.now.timeIntervalSince1970 - Diagnostics.launch) * 1000
                Diagnostics.log.notice("App initialized after process start (ms): \(ms,privacy:.public)")
            }
        }
    #endif
    @UIApplicationDelegateAdaptor(AppDelegate.self) var delegate
    @Environment(\.scenePhase) var phase

    @State private var store = Store.shared
    var body: some Scene {
        WindowGroup {
            let ready = !store.bootstrapping && store.wallPresented
            let connection = Connection(
                session: ready ? store.session : nil, active: phase == .active, network: store.networkRevision)
            Group {
                if store.bootstrapping {
                    Iris.black.ignoresSafeArea()
                } else if store.session == nil {
                    SignInView()
                } else if store.session?.needsPassword == true {
                    PasswordView(first: true)
                } else if !store.cameras.isEmpty && !store.wallPresented {
                    LaunchWall()
                } else if (store.user != nil || !store.cameras.isEmpty) && !store.showingLaunchStill {
                    Home()
                } else if store.offline {
                    RecorderOffline()
                } else {
                    StartingWall()
                }
            }
            .environment(store)
            .tint(Iris.accent)
            .onChange(of: store.bootstrapping, initial: true) { _, loading in
                guard !loading else { return }
                if !store.wallPresented { AfterDisplay { store.markWallPresented() }.start() }
                if store.showingLaunchStill { AfterDisplay { store.showingLaunchStill = false }.start() }
            }
            .onChange(of: phase) { _, next in
                if next == .background {
                    PrewarmedStreamHub.shared.cancelAll()
                    store.streams.suspendAll(except: store.pipStreamKey)
                } else if next == .active {
                    store.streams.reconnectAll()
                }
            }
            .onChange(of: store.networkRevision) { _, _ in
                LinkQuality.shared.reset()
                if phase == .active { store.streams.reconnectAll() }
            }
            .task(id: connection) {
                guard connection.active, let saved = connection.session, !saved.needsPassword else { return }
                await store.selectRoute(saved)
                if !Task.isCancelled { await store.refreshPush() }
            }
            .task(id: Subscription(connection: connection, server: store.api.server)) {
                if connection.active && connection.session != nil { await store.listen() }
            }
            .task(id: store.user == nil ? nil : store.pendingEvent) { await store.openEvent() }
            .task(id: phase == .active && ready ? store.networkRevision : nil) {
                if phase == .active && ready { await store.retryLogouts() }
            }
            .onReceive(NotificationCenter.default.publisher(for: UIScene.didEnterBackgroundNotification)) {
                if let scene = $0.object as? UIWindowScene { PrivacyCover.show(in: scene) }
            }
            .onReceive(NotificationCenter.default.publisher(for: UIScene.willEnterForegroundNotification)) {
                if let scene = $0.object as? UIWindowScene { PrivacyCover.hide(in: scene) }
            }
            .onOpenURL { url in Task { await store.pair(url) } }
            .modifier(Feedback())
        }
    }
    struct Subscription: Equatable {
        let connection: Connection
        let server: URL
    }
    struct Connection: Equatable {
        let session: Session?
        let active: Bool
        let network: Int
    }
}
// Keep a fast local response from replacing the still with the full grid
// during the initial scene transaction. Requests can run concurrently.
@MainActor final class AfterDisplay: NSObject {
    let action: () -> Void
    init(_ action: @escaping () -> Void) { self.action = action }
    func start() {
        let link = CADisplayLink(target: self, selector: #selector(tick))
        link.add(to: .main, forMode: .common)
    }
    private var hasTicked = false
    @objc private func tick(_ link: CADisplayLink) {
        guard hasTicked else {
            hasTicked = true
            return
        }
        link.invalidate()
        action()
    }
}

private struct StartingWall: View {
    @Environment(Store.self) var store
    @State private var still = Store.shared.initialStill?.ready
    @State private var stale = false
    var body: some View {
        VStack {
            if let still {
                Image(uiImage: still).resizable().scaledToFit().background(.black)
                    .overlay {
                        if stale {
                            Label(L.notLive, systemImage: "video.slash.fill").foregroundStyle(Iris.videoWarning)
                                .padding(6)
                                .background(.black.opacity(0.75), in: .capsule)
                        }
                    }
                    .padding(.top, 10)
                Spacer()
            } else {
                VStack(spacing: 24) {
                    ProgressView(L.connecting).tint(.white).foregroundStyle(.white)
                }
            }
        }
        .frame(maxWidth: .infinity, maxHeight: .infinity)
        .background(Iris.black.ignoresSafeArea())
        .task {
            #if JIRIS_METRICS && targetEnvironment(simulator)
                Diagnostics.mark("layout")
            #endif
            if still == nil { still = await store.initialStill?.task.value }
            try? await Task.sleep(for: .seconds(3))
            if !Task.isCancelled { stale = true }
        }
        .onChange(of: still != nil, initial: true) { _, ready in
            #if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
                if ready { Diagnostics.cachedPicture() }
            #endif
        }
    }
}

// Cover the window itself so presented sheets are protected too. Leave
// the player and the system's separate picture-in-picture window alone.
private final class PrivacyCover: UIView {
    static func show(in scene: UIWindowScene) {
        for window in scene.windows where window.rootViewController != nil && window.windowLevel == .normal {
            guard !window.subviews.contains(where: { $0 is PrivacyCover }) else { continue }
            let cover = PrivacyCover(frame: window.bounds)
            cover.backgroundColor = .black
            cover.autoresizingMask = [.flexibleWidth, .flexibleHeight]
            window.addSubview(cover)
        }
    }
    static func hide(in scene: UIWindowScene) {
        for window in scene.windows {
            for case let cover as PrivacyCover in window.subviews { cover.removeFromSuperview() }
        }
    }
}

struct Feedback: ViewModifier {
    @State private var store = Store.shared
    func body(content: Content) -> some View {
        content.alert(
            store.notice ?? "",
            isPresented: Binding(get: { store.notice != nil }, set: { if !$0 { store.notice = nil } })
        ) { Button(L.ok) { store.notice = nil } } message: {
            if store.session == nil, store.notice == L.limit { Text(L.useInvitation) }
        }
    }
}
enum HomeTab: Int, CaseIterable {
    case live, events, timeline, recorder

    static func available(admin: Bool) -> [HomeTab] { allCases.filter { $0 != .recorder || admin } }

    var title: String {
        switch self {
        case .live: L.live
        case .events: L.events
        case .timeline: L.review
        case .recorder: L.recorder
        }
    }

    var icon: String {
        switch self {
        case .live: "rectangle.grid.2x2"
        case .events: "bell"
        case .timeline: Iris.timelineIcon
        case .recorder: "gearshape"
        }
    }

    @MainActor @ViewBuilder func screen(reselection: Int) -> some View {
        switch self {
        case .live: Wall(reselection: reselection)
        case .events: EventsView(reselection: reselection)
        case .timeline: Review()
        case .recorder: Admin(reselection: reselection)
        }
    }
}

struct HomeBar: View {
    let tabs: [HomeTab]
    let selection: Int
    let select: (HomeTab) -> Void

    var body: some View {
        HStack(spacing: 0) {
            ForEach(tabs, id: \.rawValue) { tab in
                let selected = selection == tab.rawValue
                Button {
                    select(tab)
                } label: {
                    VStack(spacing: 3) {
                        Image(systemName: tab.icon)
                            .font(.system(size: 22, weight: .light)).frame(height: 25)
                            .accessibilityHidden(true)
                        Text(tab.title).font(.caption2.weight(.medium))
                            .lineLimit(1).minimumScaleFactor(0.75)
                    }
                    .foregroundStyle(selected ? Color.white : Color(white: 0.62))
                    .frame(maxWidth: .infinity, minHeight: 52)
                    .contentShape(.rect)
                }
                .buttonStyle(.plain)
                .accessibilityAddTraits(selected ? .isSelected : [])
                .accessibilityIdentifier("home.tab.\(tab.rawValue)")
                .accessibilityShowsLargeContentViewer { Label(tab.title, systemImage: tab.icon) }
            }
        }
        .dynamicTypeSize(...DynamicTypeSize.xxLarge)
        .background(.black, ignoresSafeAreaEdges: [.horizontal, .bottom])
        .accessibilityElement(children: .contain)
        .accessibilityAddTraits(.isTabBar)
    }
}

struct Home: View {
    @Environment(Store.self) var store
    @Environment(\.verticalSizeClass) private var vertical
    @State private var keyboardVisible = false
    @State private var reselections: [HomeTab: Int] = [:]

    // Never instantiate or lay out inactive tabs during launch.
    @State private var mountedTabs: Set<Int> = [0]
    var body: some View {
        @Bindable var store = store
        let tabs = HomeTab.available(admin: store.admin)
        // Keep the native tab stacks and their scroll positions. The opaque
        // inset also covers the home indicator when video scrolls underneath.
        TabView(selection: $store.tab) {
            ForEach(tabs, id: \.rawValue) { tab in
                Tab(tab.title, systemImage: tab.icon, value: tab.rawValue) {
                    Group {
                        if mountedTabs.contains(tab.rawValue) || store.tab == tab.rawValue {
                            tab.screen(reselection: reselections[tab, default: 0])
                        } else {
                            Iris.canvas.ignoresSafeArea()
                        }
                    }
                    .toolbar(.hidden, for: .tabBar)
                }
            }
        }
        .safeAreaInset(edge: .bottom, spacing: 0) {
            if !keyboardVisible && (store.tab != HomeTab.timeline.rawValue || vertical != .compact) {
                HomeBar(tabs: tabs, selection: store.tab) { tab in
                    if store.tab == tab.rawValue {
                        reselections[tab, default: 0] += 1
                    } else {
                        store.tab = tab.rawValue
                    }
                }
            }
        }
        // Remove only the tab inset while the keyboard covers it. Forms
        // still receive the keyboard safe area and can scroll to the field.
        .onReceive(NotificationCenter.default.publisher(for: UIResponder.keyboardWillShowNotification)) { _ in
            keyboardVisible = true
        }
        .onReceive(NotificationCenter.default.publisher(for: UIResponder.keyboardDidHideNotification)) { _ in
            keyboardVisible = false
        }
        .onChange(of: store.tab, initial: true) { _, next in mountedTabs.insert(next) }
        .safeAreaInset(edge: .top, spacing: 0) {
            if store.offline {
                Label(L.offline, systemImage: "wifi.slash").font(.callout.bold()).frame(maxWidth: .infinity)
                    .padding(8).foregroundStyle(Iris.accent).background(Iris.canvas)
            }
        }
        .fullScreenCover(item: $store.selectedEvent, onDismiss: {
            if store.recordingsCamera != nil { store.tab = 2 }
        }) { EventView(selection: $0).modifier(Feedback()) }
    }
}
struct SignOut: View {
    @Environment(Store.self) var store
    var body: some View { Button(L.signOut, role: .destructive) { Task { await store.logout() } } }
}
struct SignInView: View {
    @Environment(Store.self) var store
    @State private var username = ""
    @State private var password = ""
    @State private var code = ""
    @State private var useCode = false
    @State private var scanning = false
    var server: URL? { store.configured }
    @FocusState private var field: Field?
    private enum Field { case username, password, invitation }

    private func submit() {
        guard let server, !username.isEmpty, !password.isEmpty, !store.busy else { return }
        field = nil
        Task { await store.signIn(server: server, username: username, password: password) }
    }

    var body: some View {
        let login = !useCode && server != nil
        LensPage(title: login ? nil : L.invitationAction) {
            if !login {
                Text(L.inviteHint).foregroundStyle(.primary.opacity(0.7)).multilineTextAlignment(.center)
            }
            VStack(spacing: 0) {
                if login {
                    EntryField {
                        TextField(iris: L.username, text: $username)
                            .textContentType(store.isolatedTest ? nil : .username).autocorrectionDisabled()
                            .textInputAutocapitalization(.never).accessibilityIdentifier("username")
                            .focused($field, equals: .username).submitLabel(.next)
                            .onSubmit { field = .password }
                    }
                    Divider().padding(.horizontal, 16)
                    EntryField {
                        Group {
                            // Simulator mock logins use only the fixture's public demo value.
                            // A secure field triggers the system Save Password sheet after sign-in.
                            if store.isolatedTest {
                                TextField(iris: L.password, text: $password)
                                    .autocorrectionDisabled().textInputAutocapitalization(.never)
                            } else {
                                SecureField(iris: L.password, text: $password).textContentType(.password)
                            }
                        }
                        .accessibilityIdentifier("password").focused($field, equals: .password)
                        .submitLabel(.go).onSubmit { submit() }
                    }
                } else {
                    EntryField {
                        let label = server == nil ? L.invitation : L.pairCode
                        TextField(iris: label, text: $code)
                            .autocorrectionDisabled().textInputAutocapitalization(.never)
                            .focused($field, equals: .invitation)
                    }
                }
            }
            .background(Color(white: 0.105), in: .rect(cornerRadius: Iris.radius))

            if login {
                Button(L.signIn, action: submit).buttonStyle(PrimaryAction(signIn: true)).disabled(username.isEmpty || password.isEmpty)
                    .accessibilityIdentifier("login")
                Button(L.invitationAction) { useCode = true }.font(.body).frame(minHeight: 44)
            } else {
                Button(L.pair) {
                    field = nil
                    Task {
                        if let server, !code.hasPrefix("jiris:") {
                            await store.signIn(server: server, code: code)
                        } else if let url = URL(string: code) {
                            await store.pair(url)
                        } else {
                            store.notice = L.invalidLink
                        }
                    }
                }.buttonStyle(PrimaryAction()).disabled(code.isEmpty)
                if DataScannerViewController.isSupported && DataScannerViewController.isAvailable {
                    Button(L.scan, systemImage: "qrcode.viewfinder") { scanning = true }.font(.headline)
                }
                if server != nil { Button(L.signIn) { useCode = false }.font(.headline) }
            }
            if store.busy { ProgressView(L.connecting) }
        }
        .disabled(store.busy)
        .alert(
            L.connectTitle,
            isPresented: Binding(get: { store.pairing.pending != nil }, set: { if !$0 { store.pairing.pending = nil } }),
            presenting: store.pairing.pending
        ) { invitation in
            Button(role: .cancel) {}
            Button(L.connect) { store.connect(invitation) }
        } message: { invitation in
            Text(String(format: L.connectMessage, invitation.server.recorderName))
        }
        .sheet(isPresented: $scanning) {
            Scanner { value in
                scanning = false
                code = value
                if let url = URL(string: value), PairLink(url) != nil { Task { await store.pair(url) } }
            }
        }
    }
}
struct Scanner: UIViewControllerRepresentable {
    let receive: (String) -> Void
    func makeCoordinator() -> Coordinator { Coordinator(receive) }
    func makeUIViewController(context: Context) -> DataScannerViewController {
        let scanner = DataScannerViewController(recognizedDataTypes: [.barcode(symbologies: [.qr])])
        scanner.delegate = context.coordinator
        try? scanner.startScanning()
        return scanner
    }
    func updateUIViewController(_ controller: DataScannerViewController, context: Context) {}
    final class Coordinator: NSObject, DataScannerViewControllerDelegate {
        let receive: (String) -> Void
        init(_ receive: @escaping (String) -> Void) { self.receive = receive }
        func dataScanner(
            _ scanner: DataScannerViewController, didAdd addedItems: [RecognizedItem], allItems: [RecognizedItem]
        ) {
            for case .barcode(let barcode) in addedItems {
                if let value = barcode.payloadStringValue {
                    scanner.stopScanning()
                    receive(value)
                    return
                }
            }
        }
    }
}
struct PasswordView: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    let first: Bool
    @State private var current = ""
    @State private var password = ""
    var body: some View {
        if first {
            LensPage(title: L.newPassword) {
                if let server = store.session?.server {
                    Text(String(format: L.passwordFor, server.recorderName)).multilineTextAlignment(.center)
                }
                Text(L.minimum).foregroundStyle(.secondary)
                EntryField {
                    SecureField(iris: L.newPassword, text: $password).textContentType(.newPassword)
                }.background(Color(white: 0.105), in: .rect(cornerRadius: Iris.radius))
                save.buttonStyle(PrimaryAction())
                SignOut().font(.subheadline)
            }
        } else {
            Form {
                SecureField(iris: L.current, text: $current).textContentType(.password)
                Section {
                    SecureField(iris: L.newPassword, text: $password).textContentType(.newPassword)
                    save
                } footer: {
                    Text(L.minimum)
                }
            }.navigationTitle(L.newPassword).irisList()
        }
    }

    private var save: some View {
        Button(L.save) {
            Task {
                await store.perform {
                    try await store.password(Password(current: first ? nil : current, password: password))
                    if !first { dismiss() }
                }
            }
        }.disabled(password.count < 10)
    }
}
struct AccountView: View {
    @Environment(Store.self) var store
    var body: some View {
        List {
            NavigationLink {
                PasswordView(first: false)
            } label: {
                Label(L.newPassword, systemImage: "lock").labelStyle(RecorderLabel())
            }
            .accessibilityIdentifier("account.password")
            Button {
                Task {
                    await store.perform {
                        if store.notificationsEnabled {
                            try await store.setNotifications(false)
                            return
                        }
                        let allowed = try await UNUserNotificationCenter.current().requestAuthorization(options: [
                            .alert, .sound, .badge,
                        ])
                        if allowed {
                            try await store.setNotifications(true)
                        } else {
                            store.notice = L.notificationsOff
                        }
                    }
                }
            } label: {
                Label(
                    store.notificationsEnabled ? L.disableNotifications : L.notifications,
                    systemImage: store.notificationsEnabled ? "bell.slash" : "bell"
                )
                .labelStyle(RecorderLabel())
            }
            Section { SignOut() }
        }.recorderList().navigationTitle(store.user?.username ?? L.account)
    }
}
