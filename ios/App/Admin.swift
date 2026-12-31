import SwiftUI

extension Store {
    func activate(_ profile: Profile) async {
        await perform {
            _ = try await api.send(.post("profiles/\(profile.id)/activate"))
            try await reload()
        }
    }
}

struct Admin: View {
    @Environment(Store.self) var store
    var body: some View {
        NavigationStack {
            if store.admin {
                List {
                    NavigationLink(L.cameras) { Cameras() }
                        .listRowSeparator(.hidden)
                    NavigationLink(L.profiles) { Profiles() }
                        .listRowSeparator(.hidden)
                    NavigationLink(L.rules) { Rules() }
                        .listRowSeparator(.hidden)
                    NavigationLink(L.users) { Users() }
                        .listRowSeparator(.hidden)
                    NavigationLink(L.settings) { SettingsView() }
                        .listRowSeparator(.hidden)
                        .accessibilityIdentifier("admin.settings")
                    NavigationLink(L.health) { Health() }
                        .listRowSeparator(.hidden)
                    DisclosureGroup(L.more) {
                        NavigationLink(L.detection) { Detectors() }
                            .listRowSeparator(.hidden)
                        NavigationLink(L.tokens) { Tokens() }
                            .listRowSeparator(.hidden)
                        NavigationLink(L.updates) { Updates() }
                            .listRowSeparator(.hidden)
                        NavigationLink(L.history) { History() }
                            .listRowSeparator(.hidden)
                    }
                    .listRowSeparator(.hidden)
                }
                .listStyle(.plain)
                .environment(\.defaultMinListRowHeight, 56)
                .irisList()
                .irisTitle(L.recorder)
            }
        }
    }
}
