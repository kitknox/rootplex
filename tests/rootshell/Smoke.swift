import Foundation
import GhosttyKit

@main
struct Smoke {
  static func main() async throws {
    alarm(20)
    var argv: UnsafeMutablePointer<CChar>? = nil
    precondition(ghostty_init(0, &argv) == 0)
    let revision = CommandLine.arguments.count > 2 ? Int(CommandLine.arguments[2])! : Rex.apiRevision
    let transport = RexLocalSocket.transport(path: CommandLine.arguments[1])
    let socket = try await transport.openSocket(
      path: "/api/control", subprotocol: Rex.controlSubprotocol)
    let channel = try await RexControlChannel.open(
      socket: socket,
      hello: RexHello(
        apiRevision: revision, apiMinRevision: Rex.minimumRevision,
        client: RexClientInfo(platform: "macos", name: "integration", version: "1")),
      onClose: { _ in })
    defer { channel.close() }
    guard channel.revision == revision else { throw RexError.malformed("negotiation") }
    let boot = try await channel.request(
      "session.bootstrap", RexBootstrapRequest(), as: RexBootstrapResult.self
    ).value
    guard let t = boot.dataTickets?.first, let selected = boot.selectedSession,
      selected.view.windows.first?.blocks.first?.isTerminal == true
    else { throw RexError.malformed("bootstrap") }
    let sid = t.sessionId
    let bid = t.blockId
    let keymap = try await channel.send("client.keymap", RexKeymapRequest()).value()
    guard RexKeymapResult(raw: keymap.value).actions.contains(where: {
      $0.name == "rootplex_sim_open" && $0.kind == "lua"
    }) else { throw RexError.malformed("missing simulator action") }
    // Replacing the document must notify the requesting client.
    let file = URL(fileURLWithPath: CommandLine.arguments[1]).deletingLastPathComponent()
      .appendingPathComponent("plan-\(UUID().uuidString).md")
    defer { try? FileManager.default.removeItem(at: file) }
    let watch = UUID().uuidString
    _ = try await channel.request(
      Rex.terminalCreator + ".watch_file",
      RexBlockCall(sessionId: sid, blockId: bid, args: ["watch":watch, "path":file.path]),
      as: RexEmptyPayload.self)
    try Data("# Plan".utf8).write(to: file, options: .atomic)
    let changed = await withTaskGroup(of: Bool.self) { group in
      group.addTask {
        for await (_, event) in channel.events {
          if case let .session(session, .blockEvent(note)) = event, session == sid,
            note.blockID == bid, note.name == "file_changed",
            note.decode([String:String].self)?["watch"] == watch { return true }
        }
        return false
      }
      group.addTask {
        try? await Task.sleep(for: .seconds(5))
        return false
      }
      defer { group.cancelAll() }
      return await group.next() ?? false
    }
    guard changed else { throw RexError.malformed("preview watch") }
    _ = try await channel.request(
      Rex.terminalCreator + ".unwatch_file",
      RexBlockCall(sessionId: sid, blockId: bid, args: ["watch":watch]),
      as: RexEmptyPayload.self)
    let ref = RexBlockCall(sessionId: sid, blockId: bid, args: RexEmptyPayload())
    let proc = try await channel.request(RexTerminalMethod.process, ref, as: RexProcessResult.self)
      .value
    guard proc.child != nil else { throw RexError.malformed("missing process") }
    _ = try await channel.request(
      RexTerminalMethod.programStatus, ref, as: RexProgramStatusResult.self)
    let own = RexOwnBlock(sessionId: sid, blockIds: [bid], mode: "take")
    _ = try await channel.request("session.own_block", own, as: RexEmptyPayload.self)
    _ = try await channel.request(
      RexTerminalMethod.resize,
      RexBlockCall(
        sessionId: sid, blockId: bid, args: RexTerminalMethod.Resize(columns: 96, rows: 30)),
      as: RexEmptyPayload.self)
    let theme = RexTerminalMethod.SetTheme(
      foreground: (222, 222, 222), background: (0, 0, 0), cursor: (240, 240, 180), palette: [],
      isLight: false)
    _ = try await channel.request(
      RexTerminalMethod.setTheme, RexBlockCall(sessionId: sid, blockId: bid, args: theme),
      as: RexEmptyPayload.self)
    if revision >= 35 {
      let parts: [RexTerminalMethod.Input.Part] = [.init(paste: "atomic"), .init(key: "enter")]
      guard let pending = channel.rendererCall("input", RexBlockCall(
        sessionId: sid, blockId: bid, args: RexTerminalMethod.Input(parts: parts)))
      else { throw RexError.closed }
      _ = try await pending.value()
    }
    if revision >= 49 {
      let transfer = RexFileTransfer(channel: channel, transport: transport, serverKey: "smoke",
                                     isLocalSocket: true, sessionID: sid)
      let folder = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
      try FileManager.default.createDirectory(at: folder, withIntermediateDirectories: false)
      defer { try? FileManager.default.removeItem(at: folder) }
      let data = Data("smoke".utf8)
      try data.write(to: folder.appendingPathComponent("nested.txt"))
      try await transfer.upload([.data(data, name: "smoke.txt"), .directory(folder)],
                                sessionID: sid, blockID: bid, useDrop: true) { _ in }
    }
    let ds = try await RexDataStream.open(transport: transport, ticket: t.ticket)
    defer { ds.end() }
    guard let restore = GhosttySnapshotRestore(for: nil) else {
      throw RexError.malformed("restore failed")
    }
    var parser = RexTerminalStreamParser(nonce: ds.nonce)
    var size = (0, 0)
    var resized = false
    var themed = false
    var output = Data()
    func consume(_ data: Data) {
      for item in parser.feed(data) {
        switch item {
        case .message(.resize(96, 30, _, _, _)): resized = true
        case .message(.theme(let t)): themed = t.scheme == "dark"
        case .output(let bytes): output.append(bytes)
        default: break
        }
      }
    }
    while let data = try await ds.next() {
      var state = restore.feed(data, surface: nil)
      if state.state == .ready {
        size = (state.cols, state.rows)
        restore.discard()
        state = restore.feed(Data(), surface: nil)
      }
      if state.state == .failed { throw RexError.malformed("snapshot") }
      if state.state == .finished {
        consume(state.trailing)
        break
      }
    }
    guard size == (96, 30) else { throw RexError.malformed("grid") }
    _ = try await channel.request(
      "client.key", RexClientKey(sessionId: sid, blockId: bid, key: .text("rootshell-smoke")),
      as: RexEmptyPayload.self)
    while let data = try await ds.next() {
      consume(data)
      if String(decoding: output, as: UTF8.self).contains("rootshell-smoke") {
        guard resized, themed else { throw RexError.malformed("missing terminal resize or theme") }
        let split = RexNewSplit(
          sessionId: sid, anchorId: bid, direction: "horizontal", side: "after",
          layout: .shell(cwd: nil))
        _ = try await channel.request("session.new_split", split, as: RexEmptyPayload.self)
        struct Session: Encodable, Sendable { var sessionId: String }
        let view = try await channel.request(
          "session.view", Session(sessionId: sid), as: RexSessionView.self
        ).value
        guard let panes = view.windows.first?.blocks, panes.count == 2,
          let second = panes.first(where: { $0.blockId != bid && $0.isTerminal })
        else { throw RexError.malformed("split") }
        _ = try await channel.request(
          "block.close", channel.closePayload(sessionId: sid, blockId: second.blockId),
          as: RexEmptyPayload.self)
        let undo = try await channel.request(
          "client.undo_close", RexEmptyPayload(), as: RexUndoCloseResult.self
        ).value
        guard undo.blockId == second.blockId else { throw RexError.malformed("undo") }
        _ = try await channel.request(
          "block.close", channel.closePayload(sessionId: sid, blockId: second.blockId, undoable: false),
          as: RexEmptyPayload.self)
        print(
          "PASS revision \(revision) bootstrap, actions, process, ownership, Ghostty restore 96x30, resize, theme, live I/O, split and undo"
        )
        return
      }
    }
    throw RexError.closed
  }
}
