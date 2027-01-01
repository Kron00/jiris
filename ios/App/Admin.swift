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
    let reselection: Int
    @State private var display: DisplaySettings?
    @State private var expanded = false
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
                    DisclosureGroup(L.more, isExpanded: $expanded) {
                        NavigationLink(L.detection) { Detectors() }
                            .listRowSeparator(.hidden)
                        if let display = Binding($display) {
                            NavigationLink {
                                DisplayView(display: display)
                            } label: {
                                LabeledContent(L.display, value: display.wrappedValue.mode.title)
                            }
                            .listRowSeparator(.hidden)
                            .accessibilityIdentifier("admin.display")
                        }
                        NavigationLink(L.tokens) { Tokens() }
                            .listRowSeparator(.hidden)
                        NavigationLink(L.updates) { Updates() }
                            .listRowSeparator(.hidden)
                        NavigationLink(L.history) { History() }
                            .listRowSeparator(.hidden)
                    }
                    .listRowSeparator(.hidden)
                }
                .task(id: expanded) {
                    guard expanded else { return }
                    await store.perform {
                        display = try await store.api.send(Route<Settings>("settings")).display
                    }
                }
                .listStyle(.plain)
                .environment(\.defaultMinListRowHeight, 56)
                .irisList()
                .irisTitle(L.recorder)
            }
        }
        // Recorder has nested destination-based links with no bound path.
        // Only a deliberate second tap resets that stack and its list offset.
        .id(reselection)
    }
}
