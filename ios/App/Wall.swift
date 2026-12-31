import SwiftUI
import AVKit
import Photos

struct Wall: View {
    @Environment(Store.self) var store
    @Environment(\.horizontalSizeClass) var width
    @Environment(\.dynamicTypeSize) var type
    @AppStorage("wall.size") private var size = 0
    @AppStorage("wall.order") private var order = Data()
    @State private var focus: Camera?
    @State private var editing = false
    var ordered: [Camera] {
        let ids = (try? JSONDecoder().decode([String].self,from:order)) ?? []
        return ids.compactMap(store.camera) + store.cameras.filter { !ids.contains($0.id) }
    }
    var body: some View {
        NavigationStack {
            ScrollView {
                let list = ordered
                let hero = size == 0 && width != .regular
                let columns = type.isAccessibilitySize ? 1 : size == 1 ? 1 : width == .regular ? 3 : 2
                VStack(spacing:10) {
                    if hero, let first = list.first { tile(first) }
                    LazyVGrid(columns:Array(repeating:GridItem(.flexible(),spacing:10),count:columns),spacing:10) {
                        ForEach(list.dropFirst(hero ? 1 : 0)) { camera in tile(camera) }
                    }
                }.padding(.horizontal,14).padding(.vertical,6)
            }
            .overlay { if store.cameras.isEmpty { ContentUnavailableView(L.noCameras,systemImage:"video.slash") } }
            .navigationTitle(L.live)
            .toolbar {
                ToolbarItem(placement:.topBarLeading) {
                    NavigationLink { AccountView() } label: { Label(L.account,systemImage:"person.crop.circle") }
                }
                if store.admin && !store.profiles.isEmpty {
                    ToolbarItem {
                        Menu(store.profiles.first(where:{$0.active == true})?.name ?? L.profiles,systemImage:"house") {
                            ForEach(store.profiles) { profile in
                                Button(profile.name) { Task { await store.activate(profile) } }
                            }
                        }.labelStyle(.titleAndIcon)
                    }
                }
                ToolbarItem { Button(L.layout,systemImage:"square.grid.2x2") { editing = true } }
            }
            .refreshable { await store.perform { try await store.reload() } }
            .sheet(isPresented:$editing) { LayoutEditor(cameras:ordered,size:$size,order:$order).modifier(Feedback()) }
            .fullScreenCover(item:$focus) { camera in
                if let current = store.camera(camera.id) { CameraView(camera:current).modifier(Feedback()) }
                else { Color.clear.onAppear { focus = nil } }
            }
        }
    }
    func tile(_ camera:Camera) -> some View {
        Button { focus = camera } label: {
            Feed(camera:camera,active:store.tab == 0 && focus == nil).aspectRatio(16/9,contentMode:.fit)
                .clipShape(.rect(cornerRadius:16))
        }.buttonStyle(.plain).accessibilityIdentifier("camera."+camera.id)
    }
}
struct LayoutEditor: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @State var cameras:[Camera]
    @Binding var size:Int
    @Binding var order:Data
    var body: some View {
        NavigationStack {
            List {
                Picker(L.size,selection:$size) {
                    Text(L.featured).tag(0); Text(L.large).tag(1); Text(L.grid).tag(2)
                }.pickerStyle(.segmented)
                ForEach(cameras) { Text($0.title) }.onMove { cameras.move(fromOffsets:$0,toOffset:$1) }
            }
            .environment(\.editMode,.constant(.active))
            .navigationTitle(L.layout)
            .toolbar { Button(L.done) {
                Task { await store.perform {
                    let ids = cameras.map(\.id)
                    if store.admin { _ = try await store.api.send(Route<Empty>("cameras/order","PUT",ids)) }
                    order = try JSONEncoder().encode(ids)
                    dismiss()
                } }
            } }
        }
    }
}
struct Feed: View {
    @Environment(Store.self) var store
    @Environment(\.scenePhase) var phase
    let camera: Camera
    var active = true
    var main = false
    @State var playback = Playback()
    var preferHLS = false
    var talk = false
    var scale: CGFloat = 1
    struct Request: Equatable { let active, hls, talk:Bool; let state,id:String }
    var body: some View {
        let running = active && (phase == .active || (main && playback.pip?.isPictureInPictureActive == true))
        let live = running && playback.state == .live && camera.status.state == "online"
        Color.black
            .overlay { PlayerSurface(playback:playback).scaleEffect(scale).clipped().accessibilityHidden(true) }
            .overlay {
                if !live {
                    ZStack {
                        Color(white:0.085).opacity(0.93)
                        if playback.state == .connecting && camera.status.state == "online" { ProgressView().tint(.white).accessibilityLabel(L.connecting) }
                        else { Label(camera.status.problem.map { L.failure(APIError($0)) } ?? L.notLive,systemImage:"video.slash.fill").font(.callout.bold()).foregroundStyle(.orange) }
                    }
                }
            }
            .overlay(alignment:.bottomLeading) {
                HStack(spacing:6) {
                    if live { Circle().fill(.mint).frame(width:7,height:7).accessibilityLabel(L.live) }
                    Text(camera.title).font(.subheadline.weight(.semibold)).lineLimit(2)
                }.padding(.horizontal,10).padding(.vertical,6).background(.black.opacity(0.62),in:.capsule).padding(8)
            }
            .foregroundStyle(.white)
            .accessibilityElement(children:.combine)
            .task(id:Request(active:running,hls:preferHLS,talk:talk,state:camera.status.state,id:camera.id)) {
                if running { await playback.live(api:store.api,camera:camera,main:main,preferHLS:preferHLS,talk:talk) }
                else { playback.stop() }
            }
            .onDisappear { playback.stop() }
    }
}
struct CameraView: View {
    @Environment(Store.self) var store
    @Environment(\.dismiss) var dismiss
    @Environment(\.verticalSizeClass) var height
    let camera:Camera
    @State private var playback = Playback()
    @State private var zoom:CGFloat = 1
    @GestureState private var magnification:CGFloat = 1
    @State private var controls = false
    @State private var hls = false
    @State private var talk = false
    @State private var pipRequested = false
    var body: some View {
        ZStack {
            Color.black.ignoresSafeArea()
            Feed(camera:camera,main:true,playback:playback,preferHLS:hls,talk:talk,scale:zoom*magnification)
                .aspectRatio(16/9,contentMode:.fit)
                .gesture(MagnifyGesture().updating($magnification) { value,state,_ in state = value.magnification }
                    .onEnded { zoom = min(6,max(1,zoom*$0.magnification)) })
                .onTapGesture(count:2) { zoom = 1 }
                .accessibilityAdjustableAction { direction in zoom = min(6,max(1,zoom + (direction == .increment ? 1 : -1))) }
            VStack {
                HStack { Button(L.close,systemImage:"xmark") { dismiss() }; Spacer() }
                Spacer()
                ScrollView(.horizontal) {
                    HStack(spacing:16) {
                        if camera.can?.audio != false {
                            Button(playback.muted ? L.listen:L.mute,systemImage:playback.muted ? "speaker.slash.fill":"speaker.wave.2.fill") { playback.muted.toggle() }
                        }
                        if store.controls && camera.can?.ptz == true {
                            Button(L.move,systemImage:"move.3d") { controls = true }
                        }
                        if store.controls && camera.can?.talk == true && playback.peer != nil {
                            Button(playback.talking ? L.stopTalk:L.talk,systemImage:playback.talking ? "mic.fill":"mic") {
                                Task {
                                    if talk { talk = false }
                                    else if await AVAudioApplication.requestRecordPermission() { talk = true }
                                    else { store.notice = L.microphone }
                                }
                            }.tint(playback.talking ? .red:.white)
                        }
                        Button(L.snapshot,systemImage:"camera.fill") { Task { await saveImage() } }
                        if AVPictureInPictureController.isPictureInPictureSupported() {
                            Button(L.pip,systemImage:"pip.enter") { hls = true; pipRequested = true }
                        }
                    }.padding(4)
                }.scrollBounceBehavior(.basedOnSize).fixedSize(horizontal:height != .compact,vertical:true)
            }
            .padding().buttonStyle(.glass).controlSize(.large).labelStyle(.iconOnly)
        }
        .preferredColorScheme(.dark).tint(.white)
        .sheet(isPresented:$controls) { Movement(camera:camera).presentationDetents([.medium,.large]).modifier(Feedback()) }
        .task(id:pipRequested) {
            guard pipRequested else { return }
            defer { pipRequested = false }
            for _ in 0..<50 {
                if playback.pip?.isPictureInPicturePossible == true, playback.state == .live { playback.pip?.startPictureInPicture(); return }
                try? await Task.sleep(for:.milliseconds(200))
                if Task.isCancelled { return }
            }
            store.notice = L.notLive
        }
        .onAppear { try? AVAudioSession.sharedInstance().setCategory(.playback,mode:.moviePlayback) }
    }
    func saveImage() async {
        await store.perform {
            let data = try await store.api.image("cameras/\(camera.id)/snapshot")
            try await Photos.save(data:data)
            store.notice = L.saved
        }
    }
}
enum Photos {
    static func save(data:Data? = nil,file:URL? = nil) async throws {
        guard await PHPhotoLibrary.requestAuthorization(for:.addOnly) == .authorized else { throw APIError("photo_permission") }
        try await PHPhotoLibrary.shared().performChanges {
            if let data { PHAssetCreationRequest.forAsset().addResource(with:.photo,data:data,options:nil) }
            if let file { PHAssetChangeRequest.creationRequestForAssetFromVideo(atFileURL:file) }
        }
    }
}
struct Movement: View {
    @Environment(Store.self) var store
    let camera:Camera
    var body: some View {
        ScrollView {
            VStack(spacing:10) {
                move(L.up,"chevron.up",PTZ(tilt:0.6))
                HStack {
                    move(L.left,"chevron.left",PTZ(pan:-0.6))
                    move(L.home,"house",PTZ(action:"home"))
                    move(L.right,"chevron.right",PTZ(pan:0.6))
                }
                move(L.down,"chevron.down",PTZ(tilt:-0.6))
                HStack {
                    move(L.zoomOut,"minus.magnifyingglass",PTZ(zoom:-0.5))
                    move(L.zoomIn,"plus.magnifyingglass",PTZ(zoom:0.5))
                }
                ForEach(camera.can?.presets ?? []) { preset in
                    move(preset.name,"scope",PTZ(action:"preset",presetId:preset.id)).labelStyle(.titleAndIcon)
                }
            }.padding().labelStyle(.iconOnly).buttonStyle(.bordered).controlSize(.large)
        }
    }
    func move(_ title:String,_ icon:String,_ command:PTZ) -> some View {
        Button(title,systemImage:icon) { Task { await store.perform {
            _ = try await store.api.send(Route<Empty>("cameras/\(camera.id)/ptz","POST",command))
        } } }
    }
}
