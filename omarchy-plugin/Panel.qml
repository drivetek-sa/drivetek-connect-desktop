import QtQuick
import QtQuick.Controls
import Quickshell
import Quickshell.Io
import qs.Commons
import qs.Commons as Commons
import qs.Ui
import "Model.js" as Model

// Drivetek Connect in the bar. Everything comes from the desktop client that
// is already running; this widget never holds a session or credentials.
//
//   read   bin/dtc-ctl status: OLM's GET /status on /run/<client>/olm.sock
//          (world-writable, unprivileged), parsed by Model.js. Every
//          refreshIntervalSec, on opening the panel, and every 2 s while an
//          action is waiting for the tunnel to change.
//   act    bin/dtc-ctl action: the daemon's manager.sock delivers a UI action
//          to this user's running client UI, which connects or disconnects
//          exactly as its own tray switch does (Drivetek Connect only; the
//          stock client only takes "show"). No UI running: start the app,
//          then retry the action once.
//
// <client> is drivetek-connect or pangolin-client (the stock app this is a
// rebrand of); they share the protocol.
//
//   exit   Exit nodes, as the tray's Exit Node menu: dtc-ctl status also reads
//          the state Drivetek Connect's UI writes to
//          $XDG_RUNTIME_DIR/drivetek-connect/exit-nodes.json, and selecting
//          one is a UI action (exit:<id>, exit-none). Opening the panel asks
//          the UI to reload the list (exit-refresh). Hidden for the stock
//          client and for builds older than 0.19.0.4, which write no state.
//   drop   The Drop section: bin/dtc-drop wraps pgdrop, the Taildrop
//          stand-in over Pangolin (homelab repo, pangolin/drop/): an inbox per
//          device, a send button for each other device (file chooser, then a
//          notification) and the latest arrivals. Hidden without pgdrop.
Panel {
  id: root
  moduleName: "t1nk33r.drivetek-connect"
  ipcTarget: "t1nk33r.drivetek-connect"

  readonly property color foreground: bar ? bar.foreground : Commons.Color.foreground
  readonly property color urgent: bar ? bar.urgent : Commons.Color.urgent
  readonly property string fontFamily: bar ? bar.fontFamily : Style.font.family
  readonly property color dim: Qt.darker(root.foreground, 1.4)
  // Drivetek teal, the fold of the D in the app's own icon while connected.
  readonly property color brandTeal: "#00B8A9"

  readonly property string ctl: decodeURIComponent(Qt.resolvedUrl("bin/dtc-ctl").toString().replace(/^file:\/\//, ""))
  readonly property int refreshMs: Math.max(5, Math.min(600, Number(setting("refreshIntervalSec", 10)) || 10)) * 1000
  readonly property string clientSetting: {
    var c = String(setting("client", "auto")).trim()
    return c === "drivetek-connect" || c === "pangolin-client" ? c : "auto"
  }
  readonly property bool brandColor: setting("brandColor", true) !== false
  readonly property string dropTool: decodeURIComponent(Qt.resolvedUrl("bin/dtc-drop").toString().replace(/^file:\/\//, ""))
  property var drop: Model.parseDrop("{\"installed\":false}")
  readonly property var dropTargets: root.drop.inboxes.filter(function(b) { return !b.me })
  readonly property bool showExitNodes: root.view.canControl && root.view.exit.known && root.view.exit.nodes.length > 0
  readonly property string exitNodeName: {
    var nodes = root.view.exit.nodes
    for (var i = 0; i < nodes.length; i++) if (nodes[i].id === root.view.exit.active) return nodes[i].name
    return ""
  }

  property var view: Model.parse("{\"client\":\"\"}")
  property bool checking: true
  property real nowMs: Date.now()

  // "" | "connecting" | "disconnecting": an action was delivered and the
  // tunnel has not changed yet.
  property string pending: ""
  property real pendingSince: 0
  // One line about the last action, cleared by the next.
  property string notice: ""
  property bool noticeIsError: false
  // An action to repeat once the app we just started has attached, and
  // whether the attempt in flight is that repeat (a second "no UI" is final).
  property string retryAction: ""
  property bool retrying: false

  readonly property string name: root.view.clientName !== "" ? root.view.clientName : "Drivetek Connect"
  readonly property bool tunnelUp: ["connected", "degraded", "connecting", "error"].indexOf(root.view.state) >= 0
  readonly property bool alarming: ["degraded", "error", "daemon_down", "read_error"].indexOf(root.view.state) >= 0

  readonly property string stateText: {
    if (root.checking) return "Checking…"
    if (root.pending === "connecting") return "Connecting…"
    if (root.pending === "disconnecting") return "Disconnecting…"
    switch (root.view.state) {
    case "connected": return root.view.sitesTotal > 0 ? "Connected · " + root.view.sitesUp + "/" + root.view.sitesTotal + " sites" : "Connected"
    case "degraded": return "Connected · no site reachable"
    case "connecting": return "Connecting…"
    case "error": return "Error"
    case "disconnected": return "Disconnected"
    case "daemon_down": return "Background service not running"
    case "no_client": return "Not running"
    default: return "Could not read status"
    }
  }

  readonly property string tooltip: {
    var lines = [root.name + " · " + root.stateText]
    if (root.tunnelUp && root.view.address !== "") lines.push(root.view.address + (root.view.org !== "" ? "  ·  " + root.view.org : ""))
    if (root.exitNodeName !== "") lines.push("Exit node " + root.exitNodeName)
    if (root.view.error !== "") lines.push(root.view.error)
    if (root.notice !== "") lines.push(root.notice)
    lines.push("Click: details · Right-click: open " + root.name)
    return lines.join("\n")
  }

  implicitWidth: button.implicitWidth
  implicitHeight: button.implicitHeight

  onOpenedChanged: if (opened) { root.refresh(); root.refreshDrop(); root.refreshExitNodes() }
  onClientSettingChanged: { root.checking = true; root.refresh() }

  function firstLine(text) {
    var lines = String(text || "").split("\n")
    for (var i = 0; i < lines.length; i++) {
      var l = lines[i].trim()
      if (l !== "") return l.length > 120 ? l.slice(0, 120) : l
    }
    return ""
  }

  function say(text, isError) {
    root.notice = text
    root.noticeIsError = isError === true
  }

  function refresh() {
    if (statusProc.running) { statusProc.again = true; return }
    statusProc.gotOutput = false
    statusProc.command = ["python3", "-I", root.ctl, "status", root.clientSetting]
    statusProc.running = true
  }

  function apply(text) {
    var v = Model.parse(text)
    root.view = v
    root.checking = false
    root.nowMs = Date.now()
    if (root.pending === "connecting" && ["connected", "degraded", "error"].indexOf(v.state) >= 0) root.pending = ""
    if (root.pending === "disconnecting" && ["disconnected", "no_client", "daemon_down"].indexOf(v.state) >= 0) root.pending = ""
    if (root.pending !== "" && Date.now() - root.pendingSince > 25000) {
      root.say("No change after 25 s. An older " + root.name + " build ignores this; use its window.", true)
      root.pending = ""
    }
  }

  function isExitAction(action) { return action.indexOf("exit") === 0 }

  function act(action) {
    if (actionProc.running || root.view.client === "") return
    if ((action === "connect" || action === "disconnect" || root.isExitAction(action)) && !root.view.canControl) return
    root.say("", false)
    actionProc.action = action
    actionProc.client = root.view.client
    actionProc.command = ["python3", "-I", root.ctl, "action", action, root.view.client]
    actionProc.running = true
  }

  function toggleConnection() {
    if (root.pending !== "") return
    root.act(root.tunnelUp ? "disconnect" : "connect")
  }

  function actionDone(action, client, code, err) {
    var name = Model.parse(JSON.stringify({ client: client })).clientName
    var wasRetry = root.retrying
    root.retrying = false
    if (code === 0) {
      if (action === "connect" || action === "disconnect") {
        root.pending = action === "connect" ? "connecting" : "disconnecting"
        root.pendingSince = Date.now()
        root.refresh()
      }
      if (root.isExitAction(action)) root.followExitNodes()
      return
    }
    if (code === 3 && !wasRetry) {
      // No UI for this user: start the app (it attaches to the daemon) and
      // repeat the action once it has had time to.
      root.say("Starting " + name + "…", false)
      Quickshell.execDetached([client])
      root.retryAction = action
      retryTimer.restart()
      return
    }
    if (code === 3) root.say(name + " did not start.", true)
    else if (code === 4) root.say(name + "'s background service is not running.", true)
    else root.say(root.firstLine(err) || (action + " failed (" + code + ")"), true)
  }

  // Asks the UI to reload the org's exit nodes; quiet, since it only freshens
  // a list that is already shown.
  function refreshExitNodes() {
    if (!root.view.canControl || !root.view.daemon || quietProc.running) return
    quietProc.command = ["python3", "-I", root.ctl, "action", "exit-refresh", root.view.client]
    quietProc.running = true
    root.followExitNodes()
  }

  // The UI writes the new state once the server or olm has answered.
  function followExitNodes() {
    exitFollow.left = 3
    exitFollow.restart()
  }

  function refreshDrop() {
    if (dropProc.running) return
    dropProc.gotOutput = false
    dropProc.command = [root.dropTool, "status"]
    dropProc.running = true
  }

  // The file chooser takes over from here, so get the panel out of the way.
  function sendTo(inbox) {
    if (!inbox) return
    Quickshell.execDetached([root.dropTool, "send", inbox])
    root.close()
  }

  function openPath(path) {
    if (path) Quickshell.execDetached(["xdg-open", path])
  }

  Process { id: quietProc }

  Timer {
    id: exitFollow
    property int left: 0
    interval: 1200
    repeat: true
    onTriggered: {
      root.refresh()
      if (--left <= 0) stop()
    }
  }

  Process {
    id: dropProc
    property bool gotOutput: false
    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        dropProc.gotOutput = true
        root.drop = Model.parseDrop(text)
      }
    }
    onRunningChanged: {
      if (running) return
      Qt.callLater(function() { if (!dropProc.gotOutput) root.drop = Model.parseDrop("{\"installed\":false}") })
    }
  }

  Timer {
    interval: 4000
    running: root.opened && root.drop.installed
    repeat: true
    onTriggered: root.refreshDrop()
  }

  Process {
    id: statusProc
    property bool gotOutput: false
    property bool again: false
    stdout: StdioCollector {
      waitForEnd: true
      onStreamFinished: {
        statusProc.gotOutput = true
        root.apply(text)
      }
    }
    onRunningChanged: {
      if (running) return
      Qt.callLater(function() {
        // FailedToStart (no python3) emits no output at all.
        if (!statusProc.gotOutput) root.apply("")
        if (statusProc.again) { statusProc.again = false; root.refresh() }
      })
    }
  }

  Process {
    id: actionProc
    property string action: ""
    property string client: ""
    property bool exitedSeen: false
    stderr: StdioCollector { id: actionErr; waitForEnd: true }
    onRunningChanged: if (running) exitedSeen = false
    onExited: function(exitCode, exitStatus) {
      exitedSeen = true
      var a = action, c = client
      Qt.callLater(function() { root.actionDone(a, c, exitStatus === 0 ? exitCode : -1, actionErr.text) })
    }
  }

  Timer {
    id: retryTimer
    interval: 4000
    onTriggered: {
      var a = root.retryAction
      root.retryAction = ""
      if (a === "" || actionProc.running) return
      root.refresh()
      root.retrying = true
      actionProc.action = a
      actionProc.command = ["python3", "-I", root.ctl, "action", a, actionProc.client]
      actionProc.running = true
    }
  }

  Timer {
    interval: root.pending !== "" ? 2000 : root.refreshMs
    running: true
    repeat: true
    triggeredOnStart: true
    onTriggered: root.refresh()
  }

  IpcHandler {
    target: root.ipcTarget + ".control"
    function refresh(): string { root.refresh(); return "ok" }
    function state(): string { return JSON.stringify({ state: root.view.state, pending: root.pending, client: root.view.client, sitesUp: root.view.sitesUp, sitesTotal: root.view.sitesTotal, notice: root.notice }) }
    function connect(): string { root.act("connect"); return "ok" }
    function disconnect(): string { root.act("disconnect"); return "ok" }
    function show(): string { root.act("show"); return "ok" }
    function exitNode(id: string): string { root.act(id === "none" ? "exit-none" : "exit:" + id); return "ok" }
    function send(inbox: string): string { root.sendTo(inbox); return "ok" }
  }

  BarIconButton {
    id: button
    anchors.fill: parent
    bar: root.bar
    dimmed: !root.checking && !root.tunnelUp && !root.alarming && root.pending === ""
    tooltipText: root.tooltip
    iconComponent: Component {
      DrivetekMark {
        iconSize: Style.bar.iconCanvas
        inkFraction: 0.75
        color: root.alarming ? root.urgent : button.foreground
        foldColor: root.view.state === "connected" && root.brandColor && root.pending === "" ? root.brandTeal : color
        opacity: root.pending !== "" || root.view.state === "connecting" ? 0.6 : 1.0
      }
    }
    onPressed: function(b) {
      if (b === Qt.RightButton) root.act("show")
      else root.toggle()
    }
  }

  KeyboardPanel {
    id: panel
    anchorItem: button
    owner: root
    bar: root.bar
    open: root.opened
    contentWidth: panel.fittedContentWidth(Style.space(360))
    contentHeight: panel.fittedContentHeight(column.implicitHeight, Style.space(560))

    Flickable {
      id: flick
      anchors.fill: parent
      contentWidth: width
      contentHeight: column.implicitHeight
      clip: true
      boundsBehavior: Flickable.StopAtBounds
      flickableDirection: Flickable.VerticalFlick
      interactive: contentHeight > height
      ScrollBar.vertical: ScrollBar { policy: ScrollBar.AsNeeded }

      Column {
        id: column
        width: flick.width
        spacing: Style.space(10)

        PanelHero {
          width: parent.width
          title: root.name
          meta: root.stateText
          detail: root.tunnelUp && root.view.org !== "" ? "Organization " + root.view.org : ""
          foreground: root.foreground
          fontFamily: root.fontFamily
          iconOpacity: root.tunnelUp ? 1.0 : 0.5
          iconComponent: Component {
            DrivetekMark {
              iconSize: Style.font.display
              color: root.alarming ? root.urgent : root.foreground
              foldColor: root.view.state === "connected" ? root.brandTeal : color
            }
          }
        }

        PlainLine {
          visible: text !== ""
          text: root.view.error
          color: root.urgent
        }

        PlainLine {
          visible: text !== ""
          text: root.notice
          color: root.noticeIsError ? root.urgent : root.dim
        }

        PlainLine {
          visible: root.view.state === "no_client" && !root.checking
          text: "Neither Drivetek Connect nor the Pangolin client has a background service running. Start it with: sudo systemctl enable --now drivetek-connect"
          color: root.dim
        }

        PlainLine {
          visible: root.view.state === "daemon_down" && root.view.error === ""
          text: "The tunnel answers but " + root.name + "'s background service does not. Restart it with: sudo systemctl restart " + root.view.client
          color: root.dim
        }

        Row {
          width: parent.width
          spacing: Style.space(8)
          visible: root.view.client !== ""

          Button {
            width: root.view.canControl ? (parent.width - parent.spacing) / 2 : parent.width
            bordered: true
            visible: root.view.canControl
            enabled: root.pending === "" && !actionProc.running && root.view.daemon
            text: root.pending === "connecting" ? "Connecting…"
                : root.pending === "disconnecting" ? "Disconnecting…"
                : root.tunnelUp ? "Disconnect" : "Connect"
            onClicked: root.toggleConnection()
          }
          Button {
            width: root.view.canControl ? (parent.width - parent.spacing) / 2 : parent.width
            bordered: true
            enabled: !actionProc.running && root.view.daemon
            text: "Open " + root.name
            onClicked: root.act("show")
          }
        }

        PanelSeparator {
          width: parent.width
          visible: root.tunnelUp
          foreground: root.foreground
        }

        Column {
          width: parent.width
          spacing: Style.spacing.labelGap
          visible: root.tunnelUp

          InfoPair { label: "Address"; value: root.view.addresses.join(", ") }
          InfoPair { label: "DNS"; value: root.view.dns.join(", ") }
          InfoPair { label: "MTU"; value: root.view.mtu > 0 ? String(root.view.mtu) : "" }
          InfoPair { label: "Client"; value: root.view.version !== "" ? root.view.client + " " + root.view.version : "" }
        }

        PanelSectionHeader {
          width: parent.width
          visible: root.showExitNodes
          text: "Exit node"
          fontFamily: root.fontFamily
        }

        Column {
          width: parent.width
          spacing: Style.space(2)
          visible: root.showExitNodes

          ChoiceRow {
            width: parent.width
            label: "None"
            checked: root.view.exit.active === 0
            onChosen: root.act("exit-none")
          }
          Repeater {
            model: root.showExitNodes ? root.view.exit.nodes : []
            delegate: ChoiceRow {
              required property var modelData
              width: column.width
              label: modelData.name
              checked: root.view.exit.active === modelData.id
              onChosen: root.act("exit:" + modelData.id)
            }
          }
        }

        PlainLine {
          visible: root.showExitNodes && (root.view.exit.locked || !root.view.exit.running)
          text: root.view.exit.locked ? "Set by your organization." : "Used from the next connect."
          color: root.dim
        }

        PanelSectionHeader {
          width: parent.width
          visible: root.drop.installed
          text: "Drop · " + root.drop.device + (root.drop.waitingHere > 0 ? " · " + root.drop.waitingHere + " arriving" : "")
          fontFamily: root.fontFamily
        }

        PlainLine {
          visible: root.drop.installed && root.drop.error !== ""
          text: root.drop.error
          color: root.urgent
        }

        Column {
          width: parent.width
          spacing: Style.space(2)
          visible: root.drop.installed

          Repeater {
            model: root.drop.installed ? root.dropTargets : []
            delegate: DropTargetRow {
              required property var modelData
              width: column.width
              inbox: modelData
            }
          }
        }

        Column {
          width: parent.width
          spacing: Style.space(2)
          visible: root.drop.installed && root.drop.received.length > 0

          Text {
            textFormat: Text.PlainText
            text: "Received"
            color: root.dim
            font.family: root.fontFamily
            font.pixelSize: Style.font.caption
          }
          Repeater {
            model: root.drop.installed ? root.drop.received : []
            delegate: ReceivedRow {
              required property var modelData
              width: column.width
              item: modelData
            }
          }
        }

        Button {
          width: parent.width
          bordered: true
          visible: root.drop.installed && root.drop.dir !== ""
          text: "Open " + root.drop.dir.replace(/\/+$/, "").split("/").pop()
          onClicked: { root.openPath(root.drop.dir); root.close() }
        }

        PanelSectionHeader {
          width: parent.width
          visible: root.tunnelUp && root.view.sitesTotal > 0
          text: "Sites · " + root.view.sitesUp + "/" + root.view.sitesTotal
          fontFamily: root.fontFamily
        }

        Column {
          width: parent.width
          spacing: Style.space(6)
          visible: root.tunnelUp

          Repeater {
            model: root.tunnelUp ? root.view.sites : []
            delegate: SiteRow {
              required property var modelData
              width: column.width
              site: modelData
            }
          }
        }

        PanelSectionHeader {
          width: parent.width
          visible: root.tunnelUp && root.view.routes.length > 0
          text: "Routes"
          fontFamily: root.fontFamily
        }

        PlainLine {
          visible: root.tunnelUp && root.view.routes.length > 0
          text: root.view.routes.join("  ")
          color: root.dim
        }
      }
    }
  }

  component PlainLine: Text {
    width: parent ? parent.width : 0
    textFormat: Text.PlainText
    wrapMode: Text.Wrap
    font.family: root.fontFamily
    font.pixelSize: Style.font.bodySmall
  }

  component InfoPair: Row {
    property string label: ""
    property string value: ""

    width: parent.width
    spacing: Style.space(8)
    visible: value !== ""

    Text {
      id: pairLabel
      textFormat: Text.PlainText
      text: label
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }
    Text {
      width: parent.width - pairLabel.implicitWidth - parent.spacing
      horizontalAlignment: Text.AlignRight
      textFormat: Text.PlainText
      text: value
      color: root.foreground
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
      elide: Text.ElideMiddle
    }
  }

  // A radio row for the exit node list. Names come from the server: plain text.
  component ChoiceRow: Item {
    id: choice
    property string label: ""
    property bool checked: false
    signal chosen()
    readonly property bool canChoose: root.view.exit.changeable && !choice.checked && !actionProc.running
    readonly property color mark: root.brandColor ? root.brandTeal : root.foreground
    implicitHeight: Math.max(choiceText.implicitHeight, Style.space(22))

    Rectangle {
      anchors.fill: parent
      radius: Style.cornerRadius
      color: root.foreground
      opacity: choiceMouse.containsMouse && choice.canChoose ? 0.08 : 0
    }
    Rectangle {
      id: ring
      anchors.left: parent.left
      anchors.leftMargin: Style.space(2)
      anchors.verticalCenter: parent.verticalCenter
      width: Style.space(12)
      height: width
      radius: width / 2
      color: "transparent"
      border.width: 1
      border.color: choice.checked ? choice.mark : root.dim
      Rectangle {
        anchors.centerIn: parent
        width: parent.width - Style.space(6)
        height: width
        radius: width / 2
        visible: choice.checked
        color: choice.mark
      }
    }
    Text {
      id: choiceText
      anchors.left: ring.right
      anchors.leftMargin: Style.space(8)
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      textFormat: Text.PlainText
      text: choice.label
      color: choice.checked || choice.canChoose ? root.foreground : root.dim
      elide: Text.ElideRight
      font.family: root.fontFamily
      font.pixelSize: Style.font.body
    }
    MouseArea {
      id: choiceMouse
      anchors.fill: parent
      hoverEnabled: true
      enabled: choice.canChoose
      cursorShape: choice.canChoose ? Qt.PointingHandCursor : Qt.ArrowCursor
      onClicked: choice.chosen()
    }
  }

  // Another device's inbox: its name, files it hasn't collected yet, and a
  // send button (the whole row sends too).
  component DropTargetRow: Item {
    id: target
    property var inbox: ({})
    implicitHeight: Math.max(targetName.implicitHeight, sendButton.implicitHeight)

    Rectangle {
      anchors.fill: parent
      radius: Style.cornerRadius
      color: root.foreground
      opacity: targetMouse.containsMouse ? 0.08 : 0
    }
    MouseArea {
      id: targetMouse
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: root.sendTo(target.inbox.name)
    }
    Text {
      id: targetName
      anchors.left: parent.left
      anchors.leftMargin: Style.space(2)
      anchors.right: targetWaiting.left
      anchors.rightMargin: Style.space(8)
      anchors.verticalCenter: parent.verticalCenter
      textFormat: Text.PlainText
      text: target.inbox.name || ""
      color: root.foreground
      elide: Text.ElideRight
      font.family: root.fontFamily
      font.pixelSize: Style.font.body
    }
    Text {
      id: targetWaiting
      anchors.right: sendButton.left
      anchors.rightMargin: Style.space(8)
      anchors.verticalCenter: parent.verticalCenter
      textFormat: Text.PlainText
      text: target.inbox.waiting > 0 ? target.inbox.waiting + " not collected" : ""
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }
    PanelActionButton {
      id: sendButton
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      iconText: "󰒊"
      tooltipText: "Send files to " + (target.inbox.name || "")
      foreground: root.foreground
      fontFamily: root.fontFamily
      onClicked: root.sendTo(target.inbox.name)
    }
  }

  // A file that arrived here: click opens it.
  component ReceivedRow: Item {
    id: rec
    property var item: ({})
    implicitHeight: Math.max(recName.implicitHeight, Style.space(20))

    Text {
      id: recName
      anchors.left: parent.left
      anchors.leftMargin: Style.space(2)
      anchors.right: recAgo.left
      anchors.rightMargin: Style.space(8)
      anchors.verticalCenter: parent.verticalCenter
      textFormat: Text.PlainText
      text: rec.item.name || ""
      color: root.foreground
      font.underline: recMouse.containsMouse
      elide: Text.ElideMiddle
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }
    Text {
      id: recAgo
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      textFormat: Text.PlainText
      text: Model.agoMs((rec.item.time || 0) * 1000, root.nowMs)
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }
    MouseArea {
      id: recMouse
      anchors.fill: parent
      hoverEnabled: true
      cursorShape: Qt.PointingHandCursor
      onClicked: root.openPath(rec.item.path)
    }
  }

  // One site: a filled dot when reachable, a ring when not; its name; then
  // latency (or the path when unmeasured), or how long ago a down site was
  // last seen. Names come from the server: plain text only.
  component SiteRow: Item {
    id: siteRow
    property var site: ({})
    readonly property string trailing: {
      if (!site.connected) {
        var a = Model.ago(site.lastSeen, root.nowMs)
        return a !== "" ? "seen " + a : "down"
      }
      var rtt = Model.formatRtt(site.rttMs)
      return rtt !== "" ? site.path + " · " + rtt : site.path
    }
    implicitHeight: Math.max(siteName.implicitHeight, Style.space(14))

    Rectangle {
      id: dot
      anchors.left: parent.left
      anchors.verticalCenter: parent.verticalCenter
      width: Style.space(8)
      height: width
      radius: width / 2
      color: siteRow.site.connected ? (root.brandColor ? root.brandTeal : root.foreground) : "transparent"
      border.width: siteRow.site.connected ? 0 : 1
      border.color: root.dim
    }
    Text {
      id: siteName
      anchors.left: dot.right
      anchors.leftMargin: Style.space(8)
      anchors.right: siteTrail.left
      anchors.rightMargin: Style.space(8)
      anchors.verticalCenter: parent.verticalCenter
      textFormat: Text.PlainText
      text: siteRow.site.name || ""
      color: siteRow.site.connected ? root.foreground : root.dim
      elide: Text.ElideRight
      font.family: root.fontFamily
      font.pixelSize: Style.font.body
    }
    Text {
      id: siteTrail
      anchors.right: parent.right
      anchors.verticalCenter: parent.verticalCenter
      textFormat: Text.PlainText
      text: siteRow.trailing
      color: root.dim
      font.family: root.fontFamily
      font.pixelSize: Style.font.bodySmall
    }
  }
}
