# The sweeper is the fail-safe that lives outside the gateway. The gateway
# renews vst:expires-at while it is healthy; if it dies, these instances stop
# being renewed and this scheduled Lambda terminates them.

data "archive_file" "deadline_sweeper" {
  type        = "zip"
  source_file = "${path.module}/.lambda-sweeper/bootstrap"
  output_path = "${path.module}/.lambda-sweeper.zip"
}

resource "aws_iam_role" "deadline_sweeper" {
  name = "${var.name}-deadline-sweeper"
  assume_role_policy = jsonencode({
    Version = "2012-10-17"
    Statement = [{
      Effect = "Allow"
      Principal = {
        Service = "lambda.amazonaws.com"
      }
      Action = "sts:AssumeRole"
    }]
  })
}

resource "aws_iam_role_policy_attachment" "deadline_sweeper_logs" {
  role       = aws_iam_role.deadline_sweeper.name
  policy_arn = "arn:aws:iam::aws:policy/service-role/AWSLambdaBasicExecutionRole"
}

data "aws_iam_policy_document" "deadline_sweeper" {
  statement {
    actions   = ["ec2:DescribeInstances"]
    resources = ["*"]
  }

  statement {
    actions   = ["ec2:TerminateInstances"]
    resources = ["arn:aws:ec2:${var.aws_region}:${data.aws_caller_identity.current.account_id}:instance/*"]
    condition {
      test     = "StringEquals"
      variable = "ec2:ResourceTag/vst:managed"
      values   = ["true"]
    }
  }

  # Persistent Spot requests must be cancelled before terminating their
  # instances, otherwise EC2 launches a replacement.
  statement {
    actions   = ["ec2:CancelSpotInstanceRequests"]
    resources = ["arn:aws:ec2:${var.aws_region}:${data.aws_caller_identity.current.account_id}:spot-instances-request/*"]
  }
}

resource "aws_iam_role_policy" "deadline_sweeper" {
  name   = "${var.name}-deadline-sweeper"
  role   = aws_iam_role.deadline_sweeper.id
  policy = data.aws_iam_policy_document.deadline_sweeper.json
}

resource "aws_lambda_function" "deadline_sweeper" {
  function_name    = "${var.name}-deadline-sweeper"
  role             = aws_iam_role.deadline_sweeper.arn
  runtime          = "provided.al2023"
  handler          = "bootstrap"
  architectures    = ["x86_64"]
  filename         = data.archive_file.deadline_sweeper.output_path
  source_code_hash = data.archive_file.deadline_sweeper.output_base64sha256
  timeout          = 60
  memory_size      = 128

  environment {
    variables = {
      GRACE_SECONDS = "60"
    }
  }
}

resource "aws_cloudwatch_event_rule" "deadline_sweeper" {
  name                = "${var.name}-deadline-sweeper"
  description         = "Terminate managed worker instances whose gateway deadline expired"
  schedule_expression = "rate(1 minute)"
}

resource "aws_cloudwatch_event_target" "deadline_sweeper" {
  rule      = aws_cloudwatch_event_rule.deadline_sweeper.name
  target_id = "deadline-sweeper"
  arn       = aws_lambda_function.deadline_sweeper.arn
}

resource "aws_lambda_permission" "deadline_sweeper" {
  statement_id  = "AllowEventBridgeInvoke"
  action        = "lambda:InvokeFunction"
  function_name = aws_lambda_function.deadline_sweeper.function_name
  principal     = "events.amazonaws.com"
  source_arn    = aws_cloudwatch_event_rule.deadline_sweeper.arn
}
