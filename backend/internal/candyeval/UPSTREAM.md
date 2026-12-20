# Native intelligence checks

The four tests, UI, interaction logic, renderers, scoring, retry policy and
history formats come from the existing customized Candy plugin
`0.4.4-ciallo.1` in `/home/ye/cpa-candy-custom`. That implementation provides
candy, Ciallo, fingerprint attribution and pelican drawing. Its MIT notice is
retained in LICENSE; detector and renderer notices remain beside their assets.

The Sub2API integration replaces the host boundary with native account
discovery and `OpenAIGatewayService.Forward`. It uses no loopback API key,
temporary model, plugin executor registration or copied OAuth credentials.
The original web application is embedded inside the Sub2API sidebar route;
only authentication, API transport and host theme integration are adapted.
