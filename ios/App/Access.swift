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
    @State private var revoke: Access?
    @State private var name = ""
    @State private var role = Role.viewer
    @State private var secret: String?
    var body: some View {
        List {
            Section(header: SectionLabel(L.devices, "iphone")) {
                ForEach(items) { item in
                    VStack(alignment: .leading) {
                        LabeledContent(item.name, value: L.term(item.role.rawValue))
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
                Button(L.create) {
                    Task {
                        await store.perform {
                            let grant = try await store.api.send(
                                Route<Grant>("tokens", "POST", Agent(name: name, role: role)))
                            secret = grant.token
                            name = ""
                            store.revision += 1
                        }
                    }
                }.disabled(name.isEmpty)
                if let secret {
                    Text(L.once)
                    Text(secret).font(.body.monospaced()).textSelection(.enabled).privacySensitive()
                    Button(L.done) { self.secret = nil }
                }
            }
        }.irisList().navigationTitle(L.tokens).navigationBarTitleDisplayMode(.inline)
            .task(id: store.revision) {
                await store.perform { items = try await store.api.send(Route<[Access]>("tokens")) }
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
