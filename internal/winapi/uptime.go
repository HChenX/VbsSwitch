package winapi

var procGetTickCount64 = kernel32.NewProc("GetTickCount64")

// UptimeSeconds 返回系统已运行秒数（用于判断「执行记录之后是否重启过」）。
func UptimeSeconds() int64 {
	r, _, _ := procGetTickCount64.Call()
	return int64(r / 1000)
}
