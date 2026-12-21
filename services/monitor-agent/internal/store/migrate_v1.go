//go:build !storetest_v2

package store

// CurrentSchema 是本程式支援的最新 schema 版本，記在 PRAGMA user_version。
const CurrentSchema = 1

// migrations 依 to 遞增排列，自 v1→v2 起；首版沒有正式步驟。
var migrations []migration
