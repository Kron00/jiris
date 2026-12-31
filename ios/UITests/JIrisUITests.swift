import XCTest

final class JIrisUITests: XCTestCase {
    @MainActor
    func login(_ role:String) -> XCUIApplication {
        continueAfterFailure = false
        let app = XCUIApplication()
        app.launchArguments = ["-mock"]
        app.launch()
        let name = app.textFields["username"]
        XCTAssertTrue(name.waitForExistence(timeout:8))
        name.tap()
        name.typeText(role)
        let password = app.secureTextFields["password"]
        password.tap()
        password.typeText("demo")
        app.buttons["login"].tap()
        XCTAssertTrue(app.buttons["camera.0"].waitForExistence(timeout:12))
        return app
    }

    @MainActor
    private func selectTab(_ index:Int,in app:XCUIApplication) {
        let tab = app.tabBars.buttons.element(boundBy:index)
        XCTAssertTrue(tab.wait(for:\.isHittable,toEqual:true,timeout:8))
        tab.coordinate(withNormalizedOffset:CGVector(dx:0.5,dy:0.5)).tap()
        XCTAssertTrue(tab.wait(for:\.isSelected,toEqual:true,timeout:5))
    }

    @MainActor
    func testViewerOnlySeesThreeTabs() {
        let app = login("viewer")
        XCTAssertEqual(app.tabBars.buttons.count,3)
        selectTab(1,in:app)
        XCTAssertTrue(app.buttons["event.0"].waitForExistence(timeout:8))
    }

    @MainActor
    func testAdminPlaybackAndSettings() {
        let app = login("admin")
        XCTAssertEqual(app.tabBars.buttons.count,4)
        selectTab(2,in:app)
        XCTAssertTrue(app.buttons["review.playing"].waitForExistence(timeout:18))
        selectTab(3,in:app)
        XCTAssertTrue(app.buttons["admin.settings"].waitForExistence(timeout:5))
        app.buttons["admin.settings"].tap()
        XCTAssertTrue(app.textFields["settings.name"].waitForExistence(timeout:5))
    }
}
