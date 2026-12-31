import SwiftUI

struct Users: View {
    @Environment(Store.self) var store
    @State private var users: [User] = []
    var body: some View {
        List {
            ForEach(users) { user in
                NavigationLink {
                    UserEditor(user: user)
                } label: {
                    LabeledContent {
                        Text(L.term(user.role.rawValue))
                    } label: {
                        Label(user.username, systemImage: "person.fill").labelStyle(RecorderLabel())
                    }
                }
            }
            NavigationLink {
                UserEditor(user: nil)
            } label: {
                Label(L.add, systemImage: "plus.circle.fill").foregroundStyle(Iris.accent)
            }
        }.irisList().navigationTitle(L.users).task(id: store.revision) {
            await store.perform { users = try await store.api.send(Route<[User]>("users")) }
        }
    }
}
struct CameraSelection: View {
    @Environment(Store.self) var store
    @Binding var ids: [String]?
    var body: some View {
        Section(header: SectionLabel(L.cameras, "video")) {
            Toggle(L.all, isOn: Binding(get: { ids == nil }, set: { ids = $0 ? nil : [] }))
            if ids != nil {
                ForEach(store.cameras) { camera in Toggle(camera.title, isOn: $ids.or([]).includes(camera.id)) }
            }
        }
    }
}
struct RolePicker: View {
    @Binding var role: Role
    var body: some View {
        Picker(L.role, selection: $role) {
            ForEach(Role.allCases, id: \.self) { Text(L.term($0.rawValue)).tag($0) }
        }
    }
}
struct UserEditor: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @State var user: User?
    @State private var draft: Account
    @State private var invitation: URL?
    @State private var confirming = false
    init(user: User?) {
        _user = State(initialValue: user)
        _draft = State(
            initialValue: Account(
                username: user?.username ?? "", role: user?.role ?? .viewer, cameraIds: user?.cameraIds))
    }
    var body: some View {
        Form {
            TextField(iris: L.username, text: $draft.username).textInputAutocapitalization(.never)
                .autocorrectionDisabled()
            RolePicker(role: $draft.role)
            CameraSelection(ids: $draft.cameraIds)
            if let user {
                if let invitation {
                    ShareLink(item: invitation) { Label(L.shareInvite, systemImage: "square.and.arrow.up") }
                } else {
                    Button(L.invite) {
                        Task {
                            await store.perform {
                                let response = try await store.api.send(
                                    Route<Invitation>("pairing-codes", "POST", Invite(userId: user.id)))
                                guard PairLink(response.link) != nil else { throw APIError("invitation") }
                                invitation = response.link
                            }
                        }
                    }
                }
                if store.admin {
                    Button(L.signOutUser, role: .destructive) { confirming = true }
                        .alert(String(format: L.signOutUserTitle, user.username), isPresented: $confirming) {
                            Button(role: .cancel) {}
                            Button(L.signOutUser, role: .destructive) {
                                Task {
                                    await store.perform {
                                        _ = try await store.api.send(.post("users/\(user.id)/sign-out"))
                                        invitation = nil
                                        try await store.reload()
                                    }
                                }
                            }
                        } message: { Text(L.signOutUserMessage) }
                }
                if store.user?.id != user.id { Remove(path: "users/\(user.id)") }
            }
        }.irisList().navigationTitle(L.user).toolbar {
            Button(L.save) {
                Task {
                    await store.perform {
                        let creating = user == nil
                        user = try await store.api.send(
                            Route<User>(
                                user.map { "users/\($0.id)" } ?? "users", creating ? "POST" : "PATCH", draft))
                        try await store.reload()
                        if !creating { dismiss() }
                    }
                }
            }.disabled(draft.username.isEmpty)
        }
    }
}
struct Tokens: View {
    @Environment(Store.self) var store
    @State private var items: [Access] = []
    @State private var usernames: [String: String] = [:]
    @State private var password = ""
    @State private var passwordError: String?
    @State private var creating = false
    @State private var revoke: Access?
    @State private var name = ""
    @State private var role = Role.viewer
    @State private var secret: String?
    var body: some View {
        List {
            Section(header: SectionLabel(L.devices, "iphone")) {
                ForEach(items) { item in
                    VStack(alignment: .leading) {
                        HStack {
                            if item.id == store.session?.tokenID {
                                Image(systemName: "checkmark.circle.fill").foregroundStyle(Iris.accent)
                            }
                            Text(item.name).font(.headline)
                            Spacer()
                            Text(item.agent ? L.agentKind : L.phoneKind)
                                .font(.caption.bold()).padding(.horizontal, 8).padding(.vertical, 4)
                                .background(.quaternary, in: .capsule)
                        }
                        Text(
                            String(
                                format: L.tokenDetail, usernames[item.userId] ?? item.userId,
                                item.createdAt.formatted(date: .abbreviated, time: .omitted))
                        ).font(.subheadline).foregroundStyle(.secondary)
                        Text(L.term(item.role.rawValue)).font(.subheadline)
                        if let used = item.lastUsedAt {
                            Text(used, style: .relative).font(.subheadline)
                                .foregroundStyle(.secondary)
                        }
                    }.padding(.vertical, 4).swipeActions { Button(L.revoke, role: .destructive) { revoke = item } }
                }
            }
            Section(header: SectionLabel(L.agentToken, "key")) {
                TextField(iris: L.name, text: $name)
                RolePicker(role: $role)
                SecureField(iris: L.tokenPassword, text: $password).textContentType(.password)
                    .onChange(of: password) { passwordError = nil }
                if let passwordError { Text(passwordError).foregroundStyle(.red).font(.callout) }
                Text(L.tokenPasswordNote).font(.footnote).foregroundStyle(.secondary)
                Button(L.create) {
                    creating = true
                    Task {
                        defer { creating = false }
                        do {
                            let input = Agent(password: password, name: name, role: role)
                            let grant = try await store.api.send(Route<Grant>("tokens", "POST", input))
                            password = ""
                            passwordError = nil
                            secret = grant.token
                            name = ""
                            store.revision += 1
                        } catch let error as APIError where error.isTokenPasswordError {
                            passwordError = L.failure(error)
                        } catch { store.explain(error) }
                    }
                }.disabled(name.isEmpty || creating)
                if let secret {
                    Text(L.once)
                    Text(secret).font(.body.monospaced()).textSelection(.enabled).privacySensitive()
                    Button(L.done) { self.secret = nil }
                }
            }
        }.irisList().navigationTitle(L.tokens).navigationBarTitleDisplayMode(.inline)
            .task(id: store.revision) {
                await store.perform {
                    async let tokens = store.api.send(Route<[Access]>("tokens"))
                    let users = try await store.api.send(Route<[User]>("users"))
                    usernames = Dictionary(users.map { ($0.id, $0.username) }, uniquingKeysWith: { first, _ in first })
                    items = try await tokens
                }
            }
            .confirmationDialog(
                L.revoke, isPresented: Binding(get: { revoke != nil }, set: { if !$0 { revoke = nil } }),
                presenting: revoke
            ) { item in
                Button(L.revoke, role: .destructive) {
                    Task {
                        await store.perform {
                            _ = try await store.api.send(.delete("tokens/\(item.id)"))
                            try await store.reload()
                        }
                    }
                }
            }
    }
}

extension APIError {
    var isTokenPasswordError: Bool {
        code == "password_needed" || code == "wrong_login" || code == "invalid_credentials" || status == 429
    }
}
