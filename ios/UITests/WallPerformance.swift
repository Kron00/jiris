import XCTest

// Use MockServer/server.py --tiles 16. Launch arguments only exist on the
// simulator in Debug. No credentials, metrics or test controls ship in Release.
final class WallPerformance: XCTestCase {
    @MainActor private func start() -> XCUIApplication {
        continueAfterFailure = false
        let app = XCUIApplication()
        app.launchArguments = ["-mock", "-measure-wall"]
        app.launch()
        XCTAssertTrue(app.buttons["camera.0"].waitForExistence(timeout: 15))
        return app
    }

    @MainActor func testScrolling() {
        let app = start()
        let options = XCTMeasureOptions()
        options.iterationCount = 3
        measure(metrics: [XCTOSSignpostMetric.scrollingAndDecelerationMetric], options: options) {
            app.scrollViews.firstMatch.swipeUp()
            app.scrollViews.firstMatch.swipeDown()
        }
    }

    @MainActor func testTwentyOpens() {
        let app = start()
        let tile = app.buttons["camera.0"]
        for _ in 0..<20 {
            XCTAssertTrue(tile.wait(for: \.isHittable, toEqual: true, timeout: 8))
            tile.tap()
            let close = app.buttons["camera.close"]
            XCTAssertTrue(close.waitForExistence(timeout: 6))
            XCTAssertTrue(app.descendants(matching: .any)["camera.main.ready"].waitForExistence(timeout: 12))
            close.tap()
            XCTAssertTrue(close.waitForNonExistence(timeout: 6))
        }
        XCTAssertTrue(tile.wait(for: \.isHittable, toEqual: true, timeout: 8))
    }
}
