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
                    Section {
                        NavigationLink {
                            Cameras()
                        } label: {
                            Label(L.cameras, systemImage: "video")
                        }
                        NavigationLink {
                            Detectors()
                        } label: {
                            Label(L.detection, systemImage: "viewfinder")
                        }
                        NavigationLink {
                            Profiles()
                        } label: {
                            Label(L.profiles, systemImage: "house")
                        }
                        NavigationLink {
                            Rules()
                        } label: {
                            Label(L.rules, systemImage: "bell.badge")
                        }
                    }
                    Section {
                        NavigationLink {
                            Users()
                        } label: {
                            Label(L.users, systemImage: "person.2")
                        }
                        NavigationLink {
                            Tokens()
                        } label: {
                            Label(L.tokens, systemImage: "key")
                        }
                    }
                    Section {
                        NavigationLink {
                            SettingsView()
                        } label: {
                            Label(L.settings, systemImage: "slider.horizontal.3")
                        }.accessibilityIdentifier("admin.settings")
                        NavigationLink {
                            Health()
                        } label: {
                            Label(L.health, systemImage: "waveform.path.ecg")
                        }
                        DisclosureGroup {
                            NavigationLink {
                                Updates()
                            } label: {
                                Label(L.updates, systemImage: "arrow.triangle.2.circlepath")
                            }
                            NavigationLink {
                                History()
                            } label: {
                                Label(L.history, systemImage: "clock.arrow.circlepath")
                            }
                        } label: {
                            Label(L.more, systemImage: "ellipsis")
                        }
                    }
                }
                .labelStyle(RecorderLabel())
                .contentMargins(.top, 10, for: .scrollContent)
                .listSectionSpacing(18)
                .irisList()
                .irisTitle(L.recorder)
            }
        }
    }
}
