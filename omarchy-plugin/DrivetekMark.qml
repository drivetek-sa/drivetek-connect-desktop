import QtQuick
import QtQuick.Shapes
import qs.Commons
import qs.Commons as Commons

// The Drivetek "fold D" (drivetek-connect-desktop ui/frontend/src/assets/
// app_icon.svg), as two filled paths so it takes any colour: the D in
// `color`, the folded corner in `foldColor`. Bounds equal ink: the paths span
// x 52..~208, y 42..210 of the SVG's 180-unit box, so the mark is scaled by
// its height and centred on its width.
Item {
  id: root

  property color color: Commons.Color.foreground
  property color foldColor: root.color
  property real iconSize: Style.font.icon

  readonly property real inkX: 52
  readonly property real inkY: 42
  readonly property real inkW: 156
  readonly property real inkH: 168
  readonly property real markScale: root.height / root.inkH

  implicitHeight: Math.round(root.iconSize * 0.875)
  implicitWidth: Math.round(root.implicitHeight * root.inkW / root.inkH)

  Shape {
    width: 220
    height: 220
    preferredRendererType: Shape.CurveRenderer
    transform: [
      Scale { xScale: root.markScale; yScale: root.markScale },
      Translate {
        x: (root.width - root.inkW * root.markScale) / 2 - root.inkX * root.markScale
        y: -root.inkY * root.markScale
      }
    ]

    ShapePath {
      fillColor: root.color
      fillRule: ShapePath.OddEvenFill
      strokeColor: "transparent"
      strokeWidth: -1
      PathSvg { path: "M52 210V82L92 42H124A84 84 0 0 1 124 210ZM92 82V170H124A44 44 0 0 0 124 82Z" }
    }
    ShapePath {
      fillColor: root.foldColor
      strokeColor: "transparent"
      strokeWidth: -1
      PathSvg { path: "M52 82L92 42V82Z" }
    }
  }
}
