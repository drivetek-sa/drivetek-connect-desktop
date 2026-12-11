import QtQuick

// Runs a node-style test file (require("node:assert/strict"), require("../X.js"))
// under Qt's own JS engine, the one the shell runs Model.js in. Used by
// run.sh when `node` is absent; exits 0 on success, 1 on the first failure.
//
//   QT_QPA_PLATFORM=offscreen QML_XHR_ALLOW_FILE_READ=1 \
//     qml tests/qjs-run.qml -- tests/model.test.js
Item {
  function read(path) {
    var xhr = new XMLHttpRequest()
    xhr.open("GET", "file://" + path, false)
    xhr.send()
    if (xhr.status !== 200 && xhr.status !== 0) throw new Error("cannot read " + path)
    return xhr.responseText
  }

  function dirOf(path) { return path.substring(0, path.lastIndexOf("/")) }

  function same(a, b) {
    if (a === b) return true
    if (typeof a !== "object" || typeof b !== "object" || a === null || b === null) return false
    if (Array.isArray(a) !== Array.isArray(b)) return false
    var ka = Object.keys(a), kb = Object.keys(b)
    if (ka.length !== kb.length) return false
    for (var i = 0; i < ka.length; i++) if (!same(a[ka[i]], b[ka[i]])) return false
    return true
  }

  function makeAssert() {
    function fail(msg, a, b) { throw new Error((msg || "assertion failed") + ": " + JSON.stringify(a) + " vs " + JSON.stringify(b)) }
    var assert = function(v, msg) { if (!v) fail(msg, v, true) }
    assert.equal = function(a, b, msg) { if (a !== b) fail(msg, a, b) }
    assert.deepEqual = function(a, b, msg) { if (!same(a, b)) fail(msg, a, b) }
    assert.ok = assert
    return assert
  }

  function load(path, requireFn) {
    var module = { exports: {} }
    var fn = new Function("module", "exports", "require", "console", read(path))
    fn(module, module.exports, requireFn, console)
    return module.exports
  }

  Component.onCompleted: {
    var args = Qt.application.arguments
    var test = args[args.length - 1]
    if (test.charAt(0) !== "/") test = Qt.resolvedUrl(".").toString().replace("file://", "") + "/../" + test
    var base = dirOf(test)
    var requireFn = function(name) {
      if (name === "node:assert/strict" || name === "node:assert" || name === "assert") return makeAssert()
      return load(name.charAt(0) === "/" ? name : base + "/" + name, requireFn)
    }
    try {
      load(test, requireFn)
      Qt.exit(0)
    } catch (e) {
      console.error("FAIL " + (e && e.message ? e.message : e))
      Qt.exit(1)
    }
  }
}
