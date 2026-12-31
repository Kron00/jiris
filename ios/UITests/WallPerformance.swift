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

    @MainActor func testLargeTileAccessibilityAfterScrolling() throws {
        let app = start()
        let wall = app.scrollViews.firstMatch
        wall.swipeUp()
        wall.swipeDown()
        let tile = app.buttons["camera.0"]
        XCTAssertTrue(tile.wait(for: \.isHittable, toEqual: true, timeout: 8))
        let snapshot = try tile.snapshot()
        let frame = tile.frame
        print("Large tile after scroll: frame=\(frame), AX=\(snapshot.frame), hittable=\(tile.isHittable)")
        XCTAssertEqual(frame, snapshot.frame)
        XCTAssertTrue(app.frame.contains(frame))
        XCTAssertGreaterThan(frame.width, app.frame.width * 0.8)
        XCTAssertEqual(frame.height, frame.width * 9 / 16, accuracy: 1)
        tile.tap()
        XCTAssertTrue(app.buttons["camera.close"].waitForExistence(timeout: 8))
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
