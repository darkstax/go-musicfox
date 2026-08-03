//go:build !windows

package player

// attachJobToProcess 非 Windows 平台无操作（无 Job Object 机制，mpv 退出清理由 exec 生命周期管理）
func (p *mpvPlayer) attachJobToProcess() error {
	return nil
}

// cleanupOrphanMpv 非 Windows 平台无操作（Unix 上无此问题，mpv 随 musicfox 退出由系统回收）
func cleanupOrphanMpv() error {
	return nil
}
