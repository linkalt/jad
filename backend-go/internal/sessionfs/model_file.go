package sessionfs

import "os"

// LoadModelOptions tune LoadModelFile.
type LoadModelOptions struct {
	// CacheDir is the cache profile folder a custom cache_profile is read from; empty means
	// only the built-in names resolve.
	CacheDir string
	// Effort is the reasoning effort to apply ("" for none); the model file must list it.
	Effort string
}

// LoadModelFile reads one model file as a whole model, without a workspace or session:
// the rules of a live run apply (modelFromFields), and the effort is applied to Request
// like Config.WithModel does. A model file that sets based_on is refused.
func LoadModelFile(path string, options LoadModelOptions) (Model, error) {
	model, err := loadModel(path, "", "", cacheEnv{Dir: options.CacheDir})
	if err != nil {
		return Model{}, err
	}
	return model.withEffort(options.Effort)
}

// DefaultGlobalDir is the global folder G (JAD_GLOBAL_DIR or $HOME/.jad) as a workspace
// load finds it from the process environment; a relative JAD_GLOBAL_DIR is resolved from cwd.
func DefaultGlobalDir(cwd string) (string, error) {
	return globalDir(cwd, "", map[string]string{
		"JAD_GLOBAL_DIR": os.Getenv("JAD_GLOBAL_DIR"),
		"HOME":           os.Getenv("HOME"),
	})
}
