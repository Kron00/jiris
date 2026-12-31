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
                    Group {
                        NavigationLink(L.cameras) { Cameras() }
                        NavigationLink(L.profiles) { Profiles() }
                        NavigationLink(L.rules) { Rules() }
                        NavigationLink(L.users) { Users() }
                        NavigationLink(L.settings) { SettingsView() }
                            .accessibilityIdentifier("admin.settings")
                        NavigationLink(L.health) { Health() }
                        DisclosureGroup(L.more) {
                            NavigationLink(L.detection) { Detectors() }
                            NavigationLink(L.tokens) { Tokens() }
                            NavigationLink(L.updates) { Updates() }
                            NavigationLink(L.history) { History() }
                        }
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
