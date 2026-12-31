import SwiftUI

struct Cameras: View {
    @Environment(Store.self) var store
    var body: some View {
        List {
            NavigationLink {
                CameraEditor(camera: nil)
            } label: {
                Label(L.addCamera, systemImage: "plus.circle.fill").foregroundStyle(Iris.accent)
            }
            ForEach(store.cameras) { camera in
                NavigationLink {
                    CameraEditor(camera: camera)
                } label: {
                    HStack(spacing: 14) {
                        Thumbnail(path: "cameras/\(camera.id)/snapshot").frame(width: 100).clipShape(
                            .rect(cornerRadius: 11))
                        VStack(alignment: .leading) {
                            Text(camera.title).font(.headline)
                            Text(L.term(camera.status.state)).font(.subheadline)
                                .foregroundStyle(camera.status.state == "online" ? Color.secondary : Iris.accent)
                        }
                    }.padding(.vertical, 4)
                }
            }
        }.irisList().navigationTitle(L.cameras)
    }
}
struct CameraEditor: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    let camera: Camera?
    @State private var draft: CameraInput
    @State private var found: [Found] = []
    @State private var address = ""
    @State private var probe: Probe?
    @State private var working = false
    @State private var deleting = false
    @State private var basicLogin: Bool
    @State private var changedLogin = false
    init(camera: Camera?) {
        self.camera = camera
        _basicLogin = State(initialValue: camera?.main?.basicLogin == true || camera?.sub?.basicLogin == true)
        _draft = State(
            initialValue: CameraInput(
                name: camera?.name, username: camera?.username, onvifUrl: camera?.onvifUrl,
                enabled: camera?.enabled ?? true, audio: camera?.audio ?? true, main: camera?.main,
                sub: camera?.sub, record: camera?.record ?? Recording(mode: "continuous"),
                motion: camera?.motion ?? Motion(enabled: true, sensitivity: 50),
                detect: camera?.detect ?? Detection(enabled: true, minScore: 0.6), zones: camera?.zones))
    }
    var body: some View {
        Form {
            TextField(iris: L.name, text: $draft.name.or(""))
            Toggle(L.enabled, isOn: $draft.enabled.or(true))
            Section(header: SectionLabel(L.connection, "cable.connector")) {
                if camera == nil {
                    Button(L.discover, systemImage: "magnifyingglass") { discover() }
                    ForEach(found, id: \.address) { item in
                        Button {
                            address = item.address
                            draft.name = item.model
                        } label: {
                            VStack(alignment: .leading) {
                                Text(item.model ?? item.maker ?? L.camera)
                                Text(item.address).font(.caption)
                            }
                        }.disabled(item.added == true)
                    }
                }
                TextField(iris: L.cameraAddress, text: $address).textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                TextField(iris: L.username, text: $draft.username.or("")).textInputAutocapitalization(.never)
                    .autocorrectionDisabled()
                SecureField(iris: L.password, text: $draft.password.or(""))
                Button(L.probe) { test() }.disabled(address.isEmpty)
                if working { ProgressView() }
                if let probe { Label(probe.model ?? L.connected, systemImage: "checkmark.circle") }
                Text(L.mainStream).font(.caption).foregroundStyle(.secondary)
                TextField(iris: L.mainStream, text: $draft.main.or(Source(url: "")).url)
                    .textInputAutocapitalization(
                        .never
                    ).autocorrectionDisabled()
                Text(L.subStream).font(.caption).foregroundStyle(.secondary)
                TextField(iris: L.subStream, text: $draft.sub.or(Source(url: "")).url).textInputAutocapitalization(
                    .never
                ).autocorrectionDisabled()
                Toggle(L.audio, isOn: $draft.audio.or(true))
                Toggle(L.basicLogin, isOn: $basicLogin)
                    .onChange(of: basicLogin) { changedLogin = true }
                Text(L.basicLoginNote).font(.footnote).foregroundStyle(.secondary)
            }
            Section(header: SectionLabel(L.recording, "record.circle")) {
                Picker(L.mode, selection: $draft.record.or(Recording()).mode.or("continuous")) {
                    ForEach(["continuous", "events", "off"], id: \.self) { Text(L.term($0)).tag($0) }
                }
                Stepper(value: $draft.record.or(Recording()).preSeconds.or(5), in: 0...60) {
                    LabeledContent(L.before, value: (draft.record?.preSeconds ?? 5).formatted())
                }
                Stepper(value: $draft.record.or(Recording()).postSeconds.or(10), in: 0...300) {
                    LabeledContent(L.after, value: (draft.record?.postSeconds ?? 10).formatted())
                }
            }
            Section(header: SectionLabel(L.retention, "calendar")) {
                Toggle(
                    L.retentionAuto,
                    isOn: Binding(
                        get: { draft.record?.keepDays == nil }, set: { draft.record?.keepDays = $0 ? nil : 30 }))
                if let days = draft.record?.keepDays {
                    Stepper(value: $draft.record.or(Recording()).keepDays.or(30), in: 1...3650) {
                        LabeledContent(L.days, value: days.formatted())
                    }
                }
            }
            Section(header: SectionLabel(L.detection, "viewfinder")) {
                Toggle(L.motion, isOn: $draft.motion.or(Motion()).enabled.or(true))
                LabeledContent(L.sensitivity, value: (draft.motion?.sensitivity ?? 50).formatted())
                Slider(
                    value: Binding(
                        get: { Double(draft.motion?.sensitivity ?? 50) },
                        set: { draft.motion?.sensitivity = Int($0) }), in: 1...100, step: 1
                ) { Text(L.sensitivity) }
                Toggle(L.detection, isOn: $draft.detect.or(Detection()).enabled.or(true))
                LabeledContent(L.minimumScore, value: (draft.detect?.minScore ?? 0.6).formatted(.percent))
                Slider(value: $draft.detect.or(Detection()).minScore.or(0.6), in: 0.1...0.99, step: 0.01) {
                    Text(L.minimumScore)
                }
                DisclosureGroup(L.activity) {
                    ForEach(L.detectionLabels, id: \.self) { name in
                        Toggle(L.label(name), isOn: $draft.detect.or(Detection()).labels.or([]).includes(name))
                    }
                }
                if let camera {
                    NavigationLink(L.regions) {
                        Regions(
                            camera: camera, zones: $draft.zones.or([]),
                            masks: $draft.motion.or(Motion()).masks.or([]))
                    }
                }
            }
            if camera != nil { Button(L.removeCamera, role: .destructive) { deleting = true } }
        }.irisList().navigationTitle(camera?.title ?? L.addCamera)
            .toolbar {
                Button(L.save) { save() }.disabled(
                    (draft.name ?? "").isEmpty || (camera == nil && (draft.main?.url ?? "").isEmpty) || working)
            }
            .confirmationDialog(L.removeCamera, isPresented: $deleting) {
                Button(L.removeCamera, role: .destructive) {
                    guard let camera else { return }
                    Task {
                        await store.perform {
                            _ = try await store.api.send(.delete("cameras/\(camera.id)"))
                            try await store.reload()
                            dismiss()
                        }
                    }
                }
            }
            .onAppear { if address.isEmpty { address = camera?.onvifUrl ?? camera?.main?.url ?? "" } }
    }
    func discover() {
        Task {
            working = true
            defer { working = false }
            await store.perform {
                found = try await store.api.send(Route<[Found]>("cameras/discover", method: "POST"))
            }
        }
    }
    func test() {
        Task {
            working = true
            defer { working = false }
            await store.perform {
                let input = ProbeInput(
                    address: address, username: draft.username ?? "", password: draft.password ?? "")
                let result = try await store.api.send(Route<Probe>("cameras/probe", "POST", input))
                probe = result
                draft.onvifUrl = result.onvifUrl
                if let main = result.streams?.first(where: { $0.suggested == "main" }) ?? result.streams?.first {
                    draft.main = Source(url: main.url)
                }
                if let sub = result.streams?.first(where: { $0.suggested == "sub" }) {
                    draft.sub = Source(url: sub.url)
                }
            }
        }
    }
    func save() {
        Task {
            working = true
            defer { working = false }
            await store.perform {
                if draft.password?.isEmpty == true { draft.password = nil }
                if draft.sub?.url.isEmpty == true { draft.sub = nil }
                // An unrelated edit must never enable Basic on a second stream.
                if changedLogin || camera == nil {
                    draft.main?.basicLogin = basicLogin
                    draft.sub?.basicLogin = basicLogin
                }
                let path = camera.map { "cameras/\($0.id)" } ?? "cameras"
                _ = try await store.api.send(Route<Camera>(path, camera == nil ? "POST" : "PATCH", draft))
                try await store.reload()
                dismiss()
            }
        }
    }
}
extension Binding {
    func or<Wrapped: Sendable>(_ fallback: Wrapped) -> Binding<Wrapped> where Value == Wrapped? {
        Binding<Wrapped>(get: { wrappedValue ?? fallback }, set: { wrappedValue = $0 })
    }
}
struct Regions: View {
    @Environment(Store.self) var store
    let camera: Camera
    @Binding var zones: [Zone]
    @Binding var masks: [Polygon]
    @State private var image: UIImage?
    @State private var drawing: Polygon = []
    @State private var mask = false
    @State private var name = ""
    var body: some View {
        List {
            Section {
                if let image {
                    Image(uiImage: image).resizable().scaledToFit().overlay {
                        GeometryReader { proxy in
                            Canvas { context, size in
                                for zone in zones { paint(zone.area, .teal, context: &context, size: size) }
                                for area in masks { paint(area, .orange, context: &context, size: size) }
                                paint(drawing, .white, context: &context, size: size)
                            }
                            .contentShape(.rect)
                            .onTapGesture { point in
                                drawing.append([point.x / proxy.size.width, point.y / proxy.size.height])
                            }
                            .accessibilityLabel(L.drawHint)
                        }
                    }.listRowInsets(EdgeInsets())
                } else {
                    ProgressView()
                }
                Picker(L.area, selection: $mask) {
                    Text(L.zone).tag(false)
                    Text(L.mask).tag(true)
                }.pickerStyle(.segmented)
                if !mask { TextField(iris: L.name, text: $name) }
                Button(L.undoPoint) { drawing.removeLast() }.disabled(drawing.isEmpty)
                Button(L.add) {
                    if mask { masks.append(drawing) } else { zones.append(Zone(name: name, area: drawing)) }
                    name = ""
                    drawing = []
                }.disabled(drawing.count < 3 || (!mask && name.isEmpty))
            } footer: {
                Text(L.drawHint)
            }
            Section(header: SectionLabel(L.zones, "rectangle.dashed")) {
                ForEach(zones.indices, id: \.self) { i in Text(zones[i].name) }.onDelete {
                    zones.remove(atOffsets: $0)
                }
            }
            Section(header: SectionLabel(L.masks, "rectangle.inset.filled")) {
                ForEach(masks.indices, id: \.self) { i in LabeledContent(L.mask, value: (i + 1).formatted()) }
                    .onDelete { masks.remove(atOffsets: $0) }
            }
        }.irisList().navigationTitle(L.regions).task {
            await store.perform {
                image = UIImage(data: try await store.api.image("cameras/\(camera.id)/snapshot"))
            }
        }
    }
    func paint(_ area: Polygon, _ color: Color, context: inout GraphicsContext, size: CGSize) {
        var path = Path()
        for p in area where p.count == 2 {
            let point = CGPoint(x: p[0] * size.width, y: p[1] * size.height)
            if path.isEmpty { path.move(to: point) } else { path.addLine(to: point) }
            context.fill(
                Path(ellipseIn: CGRect(x: point.x - 3, y: point.y - 3, width: 6, height: 6)), with: .color(color))
        }
        path.closeSubpath()
        context.fill(path, with: .color(color.opacity(0.25)))
        context.stroke(path, with: .color(color), lineWidth: 2)
    }
}
