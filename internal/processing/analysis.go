package processing

// EveryAnalysisSteps are those of AnalyzerSteps every movie and episode runs:
// all but chromaprint, which only an episode with others in its season does.
var EveryAnalysisSteps = []string{"tidb", "chapter", "blackframe", "silence", "subtitle"}
