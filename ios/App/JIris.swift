import SwiftUI
import UserNotifications
import Vision
import VisionKit
import os

@main struct JIrisApp: App {
    #if DEBUG && targetEnvironment(simulator)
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
            Group {
                if store.session == nil {
                    SignInView()
                } else if store.session?.needsPassword == true {
                    NavigationStack { PasswordView(first: true) }
                } else if store.user != nil {
                    Home()
                } else if store.offline {
                    ContentUnavailableView {
                        Label(L.offline, systemImage: "wifi.slash")
                    } actions: {
                        SignOut()
                    }
                } else {
                    StartingWall()
                }
            }
            .environment(store)
            .tint(
                Color(
                    uiColor: UIColor { traits in
                        traits.userInterfaceStyle == .dark
                            ? .systemMint : UIColor(red: 0, green: 0.39, blue: 0.39, alpha: 1)
                    })
            )
            .task(id: Connection(session: store.session, active: phase == .active, network: store.networkRevision))
            {
                if phase == .active { await store.listen() }
            }
            .task(id: store.user == nil ? nil : store.pendingEvent) { await store.openEvent() }
            .onOpenURL { url in Task { await store.pair(url) } }
            .modifier(Feedback())
        }
    }
    struct Connection: Equatable {
        let session: Session?
        let active: Bool
        let network: Int
    }
}
private struct StartingWall: View {
    @Environment(Store.self) var store
    @State private var still: UIImage?
    var body: some View {
        VStack {
            if let still {
                Image(uiImage: still).resizable().scaledToFit().brightness(-0.22)
                    .overlay {
                        Label(L.notLive, systemImage: "video.slash.fill").foregroundStyle(.orange).padding(6)
                            .background(.black.opacity(0.75), in: .capsule)
                    }
                    .clipShape(.rect(cornerRadius: 16))
                    .padding(.horizontal, 14)
                Spacer()
            } else {
                ProgressView().accessibilityLabel(L.connecting)
            }
        }
        .task {
            still = await store.initialStill?.value
            #if DEBUG && targetEnvironment(simulator)
                if still != nil && !Task.isCancelled { Diagnostics.cachedPicture() }
            #endif
        }
    }
}

struct Feedback: ViewModifier {
    @State private var store = Store.shared
    func body(content: Content) -> some View {
        content.alert(
            store.notice ?? "",
            isPresented: Binding(get: { store.notice != nil }, set: { if !$0 { store.notice = nil } })
        ) { Button(L.ok) { store.notice = nil } }
    }
}
struct Home: View {
    @Environment(Store.self) var store
    var body: some View {
        @Bindable var store = store
        TabView(selection: $store.tab) {
            Tab(L.live, systemImage: "rectangle.grid.2x2.fill", value: 0) { Wall() }
            Tab(L.events, systemImage: "bell.fill", value: 1) { EventsView() }
            Tab(L.review, systemImage: "clock.arrow.trianglehead.counterclockwise.rotate.90", value: 2) {
                Review()
            }
            if store.admin { Tab(L.recorder, systemImage: "gearshape.fill", value: 3) { Admin() } }
        }
        .safeAreaInset(edge: .top, spacing: 0) {
            if store.offline {
                Label(L.offline, systemImage: "wifi.slash").font(.callout.bold()).frame(maxWidth: .infinity)
                    .padding(6).background(.orange).foregroundStyle(.black)
            }
        }
        .sheet(item: $store.selectedEvent) { EventView(event: $0).modifier(Feedback()) }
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
    @State private var custom = false
    @State private var address = ""
    var server: URL? {
        if !custom, let configured = store.configured { return configured }
        return API.address(address)
    }
    @ScaledMetric var symbol: CGFloat = 68
    var body: some View {
        NavigationStack {
            ScrollView {
                VStack(spacing: 20) {
                    Image(systemName: "camera.aperture").font(.system(size: symbol)).foregroundStyle(.teal)
                        .accessibilityHidden(true)
                    Text(L.brand).font(.largeTitle.bold())
                    if !useCode {
                        if custom || store.configured == nil {
                            TextField(L.address, text: $address).keyboardType(.URL).textInputAutocapitalization(
                                .never
                            ).autocorrectionDisabled()
                        }
                        TextField(L.username, text: $username).textContentType(.username).autocorrectionDisabled()
                            .textInputAutocapitalization(.never).accessibilityIdentifier("username")
                        SecureField(L.password, text: $password).textContentType(
                            store.isolatedTest ? .oneTimeCode : .password
                        ).accessibilityIdentifier("password")
                        Button {
                            if let server {
                                Task { await store.signIn(server: server, username: username, password: password) }
                            }
                        } label: {
                            Text(L.signIn).frame(maxWidth: .infinity)
                        }
                        .buttonStyle(.borderedProminent).disabled(
                            server == nil || username.isEmpty || password.isEmpty
                        ).accessibilityIdentifier("login")
                        Button(L.useInvitation) { useCode = true }
                        if store.configured != nil {
                            Button(custom ? L.defaultAddress : L.otherAddress) { custom.toggle() }.font(.footnote)
                        }
                    } else {
                        Text(L.inviteHint).foregroundStyle(.secondary).multilineTextAlignment(.center)
                        TextField(server == nil ? L.invitation : L.pairCode, text: $code).autocorrectionDisabled()
                            .textInputAutocapitalization(.never)
                        Button(L.pair) {
                            Task {
                                if let server, !code.hasPrefix("jiris:") {
                                    await store.signIn(server: server, code: code)
                                } else if let url = URL(string: code) {
                                    await store.pair(url)
                                } else {
                                    store.notice = L.invalidLink
                                }
                            }
                        }.buttonStyle(.borderedProminent).disabled(code.isEmpty)
                        if DataScannerViewController.isSupported && DataScannerViewController.isAvailable {
                            Button(L.scan, systemImage: "qrcode.viewfinder") { scanning = true }
                        }
                        Button(L.signIn) { useCode = false }
                    }
                    if store.busy { ProgressView() }
                }.textFieldStyle(.roundedBorder).controlSize(.large).disabled(store.busy).frame(maxWidth: 420)
                    .padding(32).padding(.top, 60).frame(maxWidth: .infinity)
            }
            .background(
                LinearGradient(colors: [.teal.opacity(0.13), .clear], startPoint: .topLeading, endPoint: .center)
            )
            .sheet(isPresented: $scanning) {
                Scanner { value in
                    scanning = false
                    code = value
                    if let url = URL(string: value), PairLink(url) != nil { Task { await store.pair(url) } }
                }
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
        Form {
            if !first { SecureField(L.current, text: $current).textContentType(.password) }
            Section {
                SecureField(L.newPassword, text: $password).textContentType(.newPassword)
                Button(L.save) {
                    Task {
                        await store.perform {
                            try await store.password(Password(current: first ? nil : current, password: password))
                            if !first { dismiss() }
                        }
                    }
                }.disabled(password.count < 10)
            } footer: {
                Text(L.minimum)
            }
            if first { SignOut() }
        }.navigationTitle(L.newPassword)
    }
}
struct AccountView: View {
    @Environment(Store.self) var store
    var body: some View {
        Form {
            NavigationLink(L.newPassword) { PasswordView(first: false) }
            Button(store.notificationsEnabled ? L.disableNotifications : L.notifications) {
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
            }
            SignOut()
        }.navigationTitle(store.user?.username ?? L.account)
    }
}
