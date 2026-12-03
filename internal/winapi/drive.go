package winapi

import "errors"

var procGetLogicalDrives = kernel32.NewProc("GetLogicalDrives")

// LogicalDrives 返回系统当前已分配的盘符位图（bit0 = A:）。
// 用 API 而不是 os.Stat：空光驱、读卡器、断开的网络盘会 Stat 失败，
// 但盘符其实已被占用，不能当作空闲盘符。
func LogicalDrives() (uint32, error) {
	r, _, _ := procGetLogicalDrives.Call()
	if r == 0 {
		return 0, errors.New("GetLogicalDrives 失败")
	}
	return uint32(r), nil
}

// LetterInUse 判断盘符是否已被占用。
func LetterInUse(letter byte) bool {
	mask, err := LogicalDrives()
	if err != nil {
		return true // 读不到时按已占用处理，避免误选
	}
	idx := letter - 'A'
	if idx > 25 {
		return true
	}
	return mask&(1<<idx) != 0
}
