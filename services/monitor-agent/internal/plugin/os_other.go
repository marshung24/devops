//go:build !linux && !darwin

package plugin

// os 模組在尚無取樣器的平台：每項能力回 unsupported。新增平台取樣器（os_<平台>.go）時，
// 本檔 build tag 須同步排除該平台。

// newOSSampler 回傳全部回 unsupported 的取樣器
func newOSSampler() osSampler { return unsupportedSampler{} }

// unsupportedSampler 的每個方法都回 unsupported
type unsupportedSampler struct{ linuxOnlyMethods }

var errNoSampler = errUnsupported("本平台未提供 os 取樣器")

func (unsupportedSampler) cpu() (cpuSample, error)               { return cpuSample{}, errNoSampler }
func (unsupportedSampler) memTotal() (uint64, error)             { return 0, errNoSampler }
func (unsupportedSampler) memAvailable() (uint64, uint64, error) { return 0, 0, errNoSampler }
func (unsupportedSampler) disk(string) (diskStat, error)         { return diskStat{}, errNoSampler }
func (unsupportedSampler) loadavg() ([3]float64, error)          { return [3]float64{}, errNoSampler }
func (unsupportedSampler) uptime() (float64, error)              { return 0, errNoSampler }
func (unsupportedSampler) netDev(string) (netCounters, error)    { return netCounters{}, errNoSampler }
