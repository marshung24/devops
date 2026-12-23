//go:build !storetest_v3

package store

// CurrentSchema 是本程式支援的最新 schema 版本，記在 PRAGMA user_version。
const CurrentSchema = 2

// migrations 依 to 遞增排列，自 v2→v3 起；v2 是起始版，沒有正式步驟。
var migrations []migration
