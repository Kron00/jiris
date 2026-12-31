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
        let password = app.secureTextFields["password"]
        password.tap()
        password.typeText("demo")
        app.buttons["login"].tap()
        XCTAssertTrue(app.buttons["camera.0"].waitForExistence(timeout: 12))
        return app
    }

    @MainActor
    private func selectTab(_ index: Int, in app: XCUIApplication) {
        let tab = app.tabBars.buttons.element(boundBy: index)
        XCTAssertTrue(tab.waitForExistence(timeout: 8))
        let point = app.coordinate(withNormalizedOffset: .zero).withOffset(
            CGVector(dx: tab.frame.midX, dy: tab.frame.midY))
        point.tap()
        if !tab.wait(for: \.isSelected, toEqual: true, timeout: 2) { point.tap() }
    }

    @MainActor
    func testViewerOnlySeesThreeTabs() {
        let app = login("viewer")
        XCTAssertEqual(app.tabBars.buttons.count, 3)
        selectTab(1, in: app)
        let event = app.buttons["event.0"]
        XCTAssertTrue(event.waitForExistence(timeout: 8))
        event.tap()
        XCTAssertTrue(app.buttons["event.star"].waitForExistence(timeout: 8))
        XCTAssertTrue(app.buttons["event.review"].exists)
        let note = app.descendants(matching: .any)["event.note"]
        XCTAssertTrue(note.exists)
        XCTAssertFalse(app.buttons["event.delete"].exists)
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
        XCTAssertEqual(app.tabBars.buttons.count, 4)
        selectTab(2, in: app)
        XCTAssertTrue(app.buttons["review.playing"].waitForExistence(timeout: 18))
        selectTab(3, in: app)
        XCTAssertTrue(app.descendants(matching: .any)["admin.settings"].waitForExistence(timeout: 5))
        app.descendants(matching: .any)["admin.settings"].tap()
        XCTAssertTrue(app.textFields["settings.name"].waitForExistence(timeout: 5))
    }
}
