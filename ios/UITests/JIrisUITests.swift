import XCTest

final class JIrisUITests: XCTestCase {
    @MainActor
    func login(_ role: String) -> XCUIApplication {
        continueAfterFailure = false
        let app = XCUIApplication()
        app.launchArguments = ["-mock"]
        app.launch()
        let name = app.textFields["username"]
        XCTAssertTrue(name.waitForExistence(timeout: 8))
        name.tap()
        name.typeText(role)
        let password = app.textFields["password"]
        password.tap()
        password.typeText("demo\n")
        let tile = app.buttons["camera.0"]
        XCTAssertTrue(tile.waitForExistence(timeout: 12))
        XCTAssertTrue(tile.wait(for: \.isHittable, toEqual: true, timeout: 8))
        return app
    }

    @MainActor
    private func selectTab(_ index: Int, in app: XCUIApplication) {
        let tab = app.buttons["home.tab.\(index)"]
        XCTAssertTrue(tab.waitForExistence(timeout: 8))
        XCTAssertTrue(tab.wait(for: \.isHittable, toEqual: true, timeout: 4))
        tab.tap()
        XCTAssertTrue(tab.wait(for: \.isSelected, toEqual: true, timeout: 2))
    }

    @MainActor
    func testDisplayModes() {
        let app = login("admin")
        selectTab(3, in: app)
        app.buttons["More"].tap()
        let row = app.descendants(matching: .any)["admin.display"]
        XCTAssertTrue(row.waitForExistence(timeout: 5))
        row.tap()
        let off = app.buttons["display.off"]
        XCTAssertTrue(off.wait(for: \.isSelected, toEqual: true, timeout: 5))
        for mode in ["wake", "always", "off"] {
            let choice = app.buttons["display.\(mode)"]
            choice.tap()
            XCTAssertTrue(choice.wait(for: \.isSelected, toEqual: true, timeout: 5))
        }
    }

    @MainActor
    func testNotificationsAndLegacyRecorder() async throws {
        func fixture(_ path: String, _ method: String, _ body: String? = nil) async throws {
            var request = URLRequest(url: URL(string: "http://localhost:8799/" + path)!)
            request.httpMethod = method
            request.setValue("Bearer admin", forHTTPHeaderField: "Authorization")
            request.setValue("application/json", forHTTPHeaderField: "Content-Type")
            request.httpBody = body.map { Data($0.utf8) }
            let (_, response) = try await URLSession.shared.data(for: request)
            XCTAssertTrue((200..<300).contains((response as! HTTPURLResponse).statusCode))
        }
        func open() -> XCUIApplication {
            let app = XCUIApplication()
            app.launchArguments = ["-mock", "-measure-wall"]
            app.launch()
            XCTAssertTrue(app.buttons["wall.menu"].waitForExistence(timeout: 12))
            app.buttons["wall.menu"].tap()
            let account = app.descendants(matching: .any)["wall.account"]
            XCTAssertTrue(account.waitForExistence(timeout: 5))
            account.tap()
            let row = app.descendants(matching: .any)["account.notifications"]
            XCTAssertTrue(row.waitForExistence(timeout: 5))
            row.tap()
            XCTAssertTrue(app.switches["notifications.phone"].firstMatch.waitForExistence(timeout: 5))
            return app
        }
        try await fixture("mock/legacy", "DELETE")
        try await fixture("api/v1/me/mutes/0", "PUT", #"{"minutes":30}"#)
        let app = open()
        XCTAssertTrue(app.switches["notifications.home"].firstMatch.waitForExistence(timeout: 5))
        let unmute = app.buttons["Unmute"].firstMatch
        XCTAssertTrue(unmute.waitForExistence(timeout: 5))
        unmute.tap()
        XCTAssertTrue(unmute.waitForNonExistence(timeout: 5))
        app.terminate()
        try await fixture("mock/legacy", "PUT")
        let old = open()
        let hidden = !old.switches["notifications.home"].firstMatch.waitForExistence(timeout: 2)
        try await fixture("mock/legacy", "DELETE")
        XCTAssertTrue(hidden)
    }

    @MainActor
    func testOnlySelectedTabStreamsAndEventsReuseWallPrefetch() async throws {
        struct Activity: Decodable {
            let streams, pictures, firstThree, pages: Int
        }
        func activity() async throws -> Activity {
            let url = try XCTUnwrap(URL(string: "http://localhost:8799/mock/activity"))
            let (data, _) = try await URLSession.shared.data(from: url)
            return try JSONDecoder().decode(Activity.self, from: data)
        }
        func waitFor(_ condition: (Activity) -> Bool) async throws -> Activity {
            let deadline = ContinuousClock.now + .seconds(8)
            var value = try await activity()
            while !condition(value), ContinuousClock.now < deadline {
                try await Task.sleep(for: .milliseconds(100))
                value = try await activity()
            }
            XCTAssertTrue(condition(value))
            return value
        }

        let before = try await activity()
        let app = login("admin")
        let wall = try await waitFor { $0.streams > 0 && $0.firstThree >= before.firstThree + 3 }
        XCTAssertEqual(wall.pictures - before.pictures, 3)
        XCTAssertEqual(wall.pages - before.pages, 1)
        XCTAssertFalse(app.buttons["event.0"].exists)

        selectTab(1, in: app)
        XCTAssertTrue(app.buttons["event.0"].waitForExistence(timeout: 5))
        XCTAssertFalse(app.buttons["camera.0"].exists)
        let events = try await waitFor { $0.streams == 0 }
        XCTAssertEqual(events.firstThree, wall.firstThree)
        XCTAssertEqual(events.pages, wall.pages)

        selectTab(2, in: app)
        _ = try await waitFor { $0.streams > 0 }
        selectTab(3, in: app)
        _ = try await waitFor { $0.streams == 0 }
        XCTAssertFalse(app.buttons["review.playing"].exists)
        selectTab(0, in: app)
        _ = try await waitFor { $0.streams > 0 }
        XCTAssertFalse(app.descendants(matching: .any)["admin.settings"].exists)
    }

    @MainActor
    func testViewerOnlySeesThreeTabs() {
        let app = login("viewer")
        XCTAssertEqual(app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH 'home.tab.'")).count, 3)
        XCTAssertFalse(app.buttons["home.tab.3"].exists)
        selectTab(1, in: app)
        let event = app.buttons["event.0"]
        XCTAssertTrue(event.waitForExistence(timeout: 8))
        event.tap()
        XCTAssertTrue(app.buttons["event.star"].waitForExistence(timeout: 8))
        app.buttons["event.more"].tap()
        XCTAssertTrue(app.buttons["event.review"].waitForExistence(timeout: 4))
        XCTAssertFalse(app.buttons["event.delete"].exists)
        app.buttons["event.addNote"].tap()
        let note = app.descendants(matching: .any)["event.note"]
        XCTAssertTrue(note.waitForExistence(timeout: 4))
        note.tap()
        note.typeText(" checked")
        let save = app.buttons["event.save"]
        XCTAssertTrue(save.waitForExistence(timeout: 4))
        XCTAssertTrue(save.isHittable)
        save.tap()
        let done = app.buttons["event.done"]
        XCTAssertTrue(done.waitForExistence(timeout: 8))
        done.tap()
        XCTAssertTrue(event.waitForExistence(timeout: 6))
    }

    @MainActor
    func testAdminPlaybackAndSettings() {
        let app = login("admin")
        XCTAssertEqual(app.buttons.matching(NSPredicate(format: "identifier BEGINSWITH 'home.tab.'")).count, 4)
        selectTab(2, in: app)
        let playback = app.buttons["review.playing"]
        XCTAssertTrue(playback.waitForExistence(timeout: 18))
        XCTAssertLessThanOrEqual(playback.frame.maxY, app.buttons["home.tab.2"].frame.minY)
        selectTab(3, in: app)
        XCTAssertTrue(app.descendants(matching: .any)["admin.settings"].waitForExistence(timeout: 5))
        app.descendants(matching: .any)["admin.settings"].tap()
        XCTAssertTrue(app.textFields["settings.name"].waitForExistence(timeout: 5))
    }

    @MainActor
    func testRecorderKeyboardCoversTabsAndDismissalRestoresThem() {
        let app = login("admin")
        selectTab(3, in: app)
        let settings = app.descendants(matching: .any)["admin.settings"]
        XCTAssertTrue(settings.waitForExistence(timeout: 5))
        settings.tap()
        let field = app.textFields["settings.name"]
        XCTAssertTrue(field.wait(for: \.isEnabled, toEqual: true, timeout: 8))
        let live = app.buttons["home.tab.0"]
        XCTAssertTrue(live.isHittable)
        let bottom = live.frame.maxY

        field.tap()
        let keyboard = app.keyboards.firstMatch
        XCTAssertTrue(keyboard.waitForExistence(timeout: 5))
        XCTAssertTrue(live.waitForNonExistence(timeout: 2))
        XCTAssertLessThanOrEqual(field.frame.maxY, keyboard.frame.minY)

        field.typeText("\n")
        XCTAssertTrue(keyboard.waitForNonExistence(timeout: 5))
        XCTAssertTrue(live.wait(for: \.isHittable, toEqual: true, timeout: 5))
        XCTAssertEqual(live.frame.maxY, bottom, accuracy: 1)
    }

    @MainActor
    func testTabsKeepPushedScreensUntilReselected() {
        let app = login("admin")
        app.buttons["wall.menu"].tap()
        let account = app.descendants(matching: .any)["wall.account"]
        XCTAssertTrue(account.waitForExistence(timeout: 4))
        account.tap()
        let password = app.descendants(matching: .any)["account.password"]
        XCTAssertTrue(password.waitForExistence(timeout: 5))

        selectTab(3, in: app)
        let settings = app.descendants(matching: .any)["admin.settings"]
        XCTAssertTrue(settings.waitForExistence(timeout: 5))
        settings.tap()
        let field = app.textFields["settings.name"]
        XCTAssertTrue(field.waitForExistence(timeout: 5))

        selectTab(0, in: app)
        XCTAssertTrue(password.waitForExistence(timeout: 5))
        selectTab(0, in: app)
        XCTAssertTrue(app.buttons["camera.0"].wait(for: \.isHittable, toEqual: true, timeout: 6))
        XCTAssertFalse(password.exists)

        selectTab(3, in: app)
        XCTAssertTrue(field.waitForExistence(timeout: 5))
        selectTab(3, in: app)
        XCTAssertTrue(settings.wait(for: \.isHittable, toEqual: true, timeout: 5))
        XCTAssertFalse(field.exists)
    }

    @MainActor
    func testReselectingLiveAndEventsScrollsToTop() {
        let app = login("viewer")
        for (index, id) in ["camera.0", "event.0"].enumerated() {
            if index != 0 { selectTab(index, in: app) }
            let first = app.buttons[id]
            XCTAssertTrue(first.wait(for: \.isHittable, toEqual: true, timeout: 8))
            let top = first.frame.minY
            app.scrollViews.firstMatch.swipeUp()
            XCTAssertTrue(first.wait(for: \.isHittable, toEqual: false, timeout: 4))
            selectTab(index, in: app)
            XCTAssertTrue(first.wait(for: \.isHittable, toEqual: true, timeout: 6))
            XCTAssertEqual(first.frame.minY, top, accuracy: 2)
        }
    }

    @MainActor
    func testScrubPinchEventCameraAndExport() throws {
        let app = login("viewer")
        selectTab(2, in: app)
        let strip = app.otherElements["review.strip"]
        XCTAssertTrue(strip.waitForExistence(timeout: 10))
        let initial = strip.value as? String
        func point(_ x: CGFloat, _ y: CGFloat) -> XCUICoordinate {
            strip.coordinate(withNormalizedOffset: CGVector(dx: x, dy: y))
        }
        point(0.2, 0.44).press(forDuration: 0.1, thenDragTo: point(0.76, 0.44),
            withVelocity: .slow, thenHoldForDuration: 0.25)
        XCTAssertNotEqual(strip.value as? String, initial)
        let before = strip.value as? String
        strip.pinch(withScale: 1.8, velocity: 1)
        XCTAssertNotEqual(strip.value as? String, before)

        let now = app.buttons["review.now"]
        now.tap()
        let previous = app.buttons["review.previous"]
        XCTAssertTrue(previous.wait(for: \.isEnabled, toEqual: true, timeout: 8))
        previous.tap()
        let pause = app.buttons["review.playing"]
        pause.tap()
        XCTAssertTrue(app.buttons["review.paused"].waitForExistence(timeout: 3))
        point(0.5, 0.9).tap()
        XCTAssertTrue(pause.waitForExistence(timeout: 3))
        pause.tap()
        let frozen = try XCTUnwrap(strip.value as? String)
        let other = app.buttons["review.camera.1"]
        other.tap()
        XCTAssertTrue(other.wait(for: \.isSelected, toEqual: true, timeout: 3))
        // The timeline for the newly selected camera arrives independently of the picture.
        let sameTime = NSPredicate(format: "value == %@", frozen)
        let synced = XCTNSPredicateExpectation(predicate: sameTime, object: strip)
        XCTAssertEqual(XCTWaiter().wait(for: [synced], timeout: 5), .completed)

        app.buttons["review.select"].tap()
        let start = app.descendants(matching: .any)["review.from"]
        XCTAssertTrue(start.waitForExistence(timeout: 3))
        let first = start.label
        point(0.38, 0.4).press(forDuration: 0.2, thenDragTo: point(0.19, 0.4))
        XCTAssertNotEqual(start.label, first)
        let end = app.descendants(matching: .any)["review.to"]
        let last = end.label
        point(0.62, 0.4).press(forDuration: 0.2, thenDragTo: point(0.54, 0.4))
        XCTAssertNotEqual(end.label, last)
        app.buttons["review.export"].tap()
        assertClipShareSheet(in: app)
    }

    @MainActor
    func testEventSharesWithoutAnotherExportAction() {
        let app = login("viewer")
        selectTab(1, in: app)
        let event = app.buttons["event.0"]
        XCTAssertTrue(event.waitForExistence(timeout: 8))
        event.tap()
        let share = app.buttons["event.export"]
        XCTAssertTrue(share.wait(for: \.isEnabled, toEqual: true, timeout: 8))
        share.tap()
        assertClipShareSheet(in: app)
    }

    @MainActor
    private func assertClipShareSheet(in app: XCUIApplication) {
        // The remote activity service replaces the presenter's accessibility tree.
        let sheet = app.otherElements["ActivityListView"]
        XCTAssertTrue(sheet.waitForExistence(timeout: 12))
    }
}

extension JIrisUITests {
    @MainActor
    func testViewerRotationControlsAndSwipe() async throws {
        XCUIDevice.shared.orientation = .portrait
        defer { XCUIDevice.shared.orientation = .portrait }
        let app = login("viewer")
        app.buttons["camera.0"].tap()
        let picture = app.descendants(matching: .any)["camera.main.ready"]
        XCTAssertTrue(picture.waitForExistence(timeout: 12))
        let first = picture.label
        let expand = app.buttons["camera.fullscreen"]
        let close = app.buttons["camera.close"]
        func requests() async throws -> Int {
            let url = try XCTUnwrap(URL(string: "http://localhost:8799/mock/main-requests"))
            let (data, _) = try await URLSession.shared.data(from: url)
            return try XCTUnwrap(JSONDecoder().decode([String: Int].self, from: data)["0"])
        }
        let initial = try await requests()
        expand.tap()
        XCTAssertTrue(expand.wait(for: \.label, toEqual: "Exit full screen", timeout: 5))
        XCTAssertGreaterThan(app.frame.width, app.frame.height)
        let closeFrame = close.frame
        XCTAssertTrue(close.waitForNonExistence(timeout: 6))
        // The former close target must now reveal controls, never dismiss.
        app.coordinate(withNormalizedOffset: .zero)
            .withOffset(CGVector(dx: closeFrame.midX, dy: closeFrame.midY)).tap()
        XCTAssertTrue(close.waitForExistence(timeout: 3))
        expand.tap()
        XCTAssertTrue(app.buttons["camera.switch.1"].waitForExistence(timeout: 5))
        XCUIDevice.shared.orientation = .landscapeLeft
        XCTAssertTrue(close.waitForNonExistence(timeout: 6))
        XCUIDevice.shared.orientation = .portrait
        XCTAssertTrue(close.waitForExistence(timeout: 5))
        let after = try await requests()
        XCTAssertEqual(initial, after)
        picture.swipeLeft()
        XCTAssertTrue(app.buttons["camera.switch.0"].waitForExistence(timeout: 5))
        XCTAssertTrue(picture.waitForExistence(timeout: 12))
        XCTAssertNotEqual(picture.label, first)
        picture.swipeRight()
        XCTAssertTrue(picture.wait(for: \.label, toEqual: first, timeout: 10))
        picture.swipeDown()
        XCTAssertTrue(close.waitForNonExistence(timeout: 5))
        selectTab(1, in: app)
        XCTAssertTrue(app.buttons["event.0"].waitForExistence(timeout: 8))
    }
}

extension JIrisUITests {
    @MainActor
    func testCameraDetailsAndTimeline() {
        let app = login("viewer")
        app.buttons["camera.0"].tap()
        let sound = app.buttons["camera.sound"]
        XCTAssertTrue(sound.waitForExistence(timeout: 8))
        let muted = sound.label
        sound.tap()
        XCTAssertNotEqual(sound.label, muted)
        let event = app.buttons["event.0"]
        XCTAssertTrue(event.waitForExistence(timeout: 8))
        event.tap()
        let done = app.buttons["event.done"]
        XCTAssertTrue(done.waitForExistence(timeout: 8))
        done.tap()
        let other = app.buttons["camera.switch.1"]
        XCTAssertTrue(other.waitForExistence(timeout: 6))
        other.tap()
        XCTAssertTrue(app.buttons["event.1"].waitForExistence(timeout: 8))
        app.buttons["camera.recordings"].tap()
        let timeline = app.buttons["review.camera.1"]
        XCTAssertTrue(timeline.waitForExistence(timeout: 8))
        XCTAssertTrue(timeline.isSelected)
    }
}
