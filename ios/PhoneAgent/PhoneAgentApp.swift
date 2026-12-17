import SwiftUI
import PhoneAgentCore

@main
struct PhoneAgentApp: App {
    var body: some Scene {
        WindowGroup {
            RootView()
        }
    }
}

struct RootView: View {
    @StateObject private var app = AppModel()

    var body: some View {
        Group {
            switch app.phase {
            case .loading:
                ProgressView("正在连接 Phone Agent…")
            case .pairing:
                PairingView(app: app)
            case .authenticated:
                HomeView(app: app)
            }
        }
        .task {
            if case .loading = app.phase {
                await app.start()
            }
        }
        .tint(Color.accentColor)
    }
}
