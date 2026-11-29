package main

func lintNegativeTestDemo() {
	var unusedVariableForLintDemo = 42
	_ = unusedVariableForLintDemo
	func unusedHelperForLintDemo() {}
}
