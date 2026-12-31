#if (DEBUG || JIRIS_METRICS) && targetEnvironment(simulator)
    import UIKit
    import os

    // Simulator-only counters for the optional XCTest performance run. No camera
    // names, addresses, credentials or images enter the log.
    @MainActor enum Diagnostics {
        #if JIRIS_METRICS
            nonisolated static let enabled = true
        #else
            nonisolated static let enabled = ProcessInfo.processInfo.arguments.contains("-measure-wall")
        #endif
        nonisolated static let log = Logger(subsystem: "JIris", category: "Simulator")
        static var seen = false
        static var closes = 0
        nonisolated static let launch: Double = {
            var info = kinfo_proc()
            var length = MemoryLayout<kinfo_proc>.size
            var mib = [CTL_KERN, KERN_PROC, KERN_PROC_PID, getpid()]
            guard sysctl(&mib, 4, &info, &length, nil, 0) == 0 else { return Date.now.timeIntervalSince1970 }
            let time = info.kp_proc.p_starttime
            return Double(time.tv_sec) + Double(time.tv_usec) / 1e6
        }()
        nonisolated static func mark(_ label: String) {
            guard enabled else { return }
            let elapsed = (Date.now.timeIntervalSince1970 - launch) * 1000
            log.notice("\(label,privacy:.public) ms \(elapsed,privacy:.public)")
        }
        static func cachedPicture() {
            guard enabled, !seen else { return }
            seen = true
            mark("still assigned")
            AfterDisplay {
                let ms = (Date.now.timeIntervalSince1970 - Diagnostics.launch) * 1000
                Diagnostics.log.notice("Cached picture after process start (ms): \(ms,privacy:.public)")
            }.start()
        }
        // XCTest reports the scroll signpost duration on Simulator but may omit
        // hitch counts. Count missed display-link deadlines during the same gesture.
        @MainActor final class ScrollFrames: NSObject {
            var link: CADisplayLink?
            var previous: Double?
            var count = 0
            var missed = 0
            var worst = 0.0
            func begin() {
                guard Diagnostics.enabled, link == nil else { return }
                count = 0
                missed = 0
                worst = 0
                previous = nil
                let next = CADisplayLink(target: self, selector: #selector(tick))
                next.preferredFrameRateRange = CAFrameRateRange(minimum: 60, maximum: 60, preferred: 60)
                next.add(to: .main, forMode: .common)
                link = next
            }
            @objc func tick(_ link: CADisplayLink) {
                if let previous {
                    let interval = link.timestamp - previous
                    worst = max(worst, interval)
                    missed += max(0, Int((interval * 60).rounded()) - 1)
                    count += 1
                }
                previous = link.timestamp
            }
            func end() {
                guard let link else { return }
                link.invalidate()
                self.link = nil
                Diagnostics.log.notice(
                    "Scroll callbacks: \(self.count,privacy:.public), missed at 60 Hz: \(self.missed,privacy:.public), longest ms: \(self.worst*1000,privacy:.public)"
                )
            }
        }
        static let scroll = ScrollFrames()
        static func sample() {
            guard enabled else { return }
            let count = closes
            Task {
                try? await Task.sleep(for: .milliseconds(800))
                var info = task_vm_info_data_t()
                var size = mach_msg_type_number_t(MemoryLayout.size(ofValue: info) / 4)
                let capacity = Int(size)
                let result = withUnsafeMutablePointer(to: &info) {
                    $0.withMemoryRebound(to: integer_t.self, capacity: capacity) {
                        task_info(mach_task_self_, task_flavor_t(TASK_VM_INFO), $0, &size)
                    }
                }
                if result == KERN_SUCCESS {
                    let bytes = info.phys_footprint
                    log.notice(
                        "Closed cameras: \(count,privacy:.public), footprint bytes: \(bytes,privacy:.public)")
                }
            }
        }
    }
#endif
