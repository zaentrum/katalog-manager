package processing

// EveryAnalysisSteps are those of AnalyzerSteps every movie and episode runs:
// all but chromaprint, which only an episode with others in its season does.
var EveryAnalysisSteps = []string{"tidb", "chapter", "blackframe", "silence", "subtitle"}

// NewFileNote is what the details of an analysis step say while the step reads
// the file a title was given in place of another: such a step is retried when
// the analyzer gives up on the title, never skipped. A worker's report of the
// step writes its own details over it.
const NewFileNote = "new file"
