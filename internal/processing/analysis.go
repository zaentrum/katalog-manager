package processing

// AnalysisSteps are the analyzer's steps: what it reads of a title's file (its
// marks and chapters). A title given another file runs them again.
var AnalysisSteps = []string{"tidb", "chapter", "chromaprint", "blackframe", "silence", "subtitle"}

// EveryAnalysisSteps are those of AnalysisSteps every movie and episode runs:
// all but chromaprint, which only an episode with others in its season does.
var EveryAnalysisSteps = []string{"tidb", "chapter", "blackframe", "silence", "subtitle"}
