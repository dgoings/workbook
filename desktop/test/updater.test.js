'use strict'

// Which install path the updater takes. updater.js needs Electron, so the
// choice lives in updateflow.js and is checked here: a Mac build signed with
// an identity installs in place through Squirrel.Mac, and one that was not
// keeps the DMG download, because Squirrel.Mac would silently refuse it.
//
// Whether a check found anything to offer is checked here too: a release
// candidate reads a feed that holds an older stable release, and that is not
// an update.

const { describe, test } = require('node:test')
const assert = require('node:assert/strict')

const { updateFlow, offeredVersion } = require('../src/main/updateflow')

describe('updateFlow', () => {
  test('a Mac build with the marker installs in place', () => {
    assert.equal(updateFlow({ platform: 'darwin', signed: true }), 'squirrel')
  })

  test('a Mac build without the marker downloads the DMG', () => {
    assert.equal(updateFlow({ platform: 'darwin', signed: false }), 'manual')
  })

  test('Windows and Linux install in place whether or not a marker exists', () => {
    for (const platform of ['win32', 'linux']) {
      assert.equal(updateFlow({ platform, signed: false }), 'squirrel')
      assert.equal(updateFlow({ platform, signed: true }), 'squirrel')
    }
  })
})

describe('offeredVersion', () => {
  test('a newer version in the feed is offered', () => {
    assert.equal(
      offeredVersion({ isUpdateAvailable: true, updateInfo: { version: '1.0.0' } }),
      '1.0.0'
    )
  })

  test('an older stable release in the feed is not offered to a candidate', () => {
    // 1.0.0-rc1 reading desktop-latest while it still holds 0.7.2: the version
    // differs from the one running, and electron-updater says it is no update.
    assert.equal(
      offeredVersion({ isUpdateAvailable: false, updateInfo: { version: '0.7.2' } }),
      null
    )
  })

  test('the version already running is not offered', () => {
    assert.equal(
      offeredVersion({ isUpdateAvailable: false, updateInfo: { version: '1.0.0-rc1' } }),
      null
    )
  })

  test('a check that resolved with nothing offers nothing', () => {
    assert.equal(offeredVersion(null), null)
    assert.equal(offeredVersion(undefined), null)
    assert.equal(offeredVersion({ isUpdateAvailable: true }), null)
  })
})
