package com.orders.api;

import org.springframework.beans.factory.annotation.Value;
import org.springframework.web.bind.annotation.*;
import java.util.List;

@RestController
@RequestMapping("/v1/orders")
public class OrderController {

    @Value("${SPRING_DATASOURCE_URL}")
    private String datasourceUrl;

    @PostMapping("")
    public OrderResponse createOrder(@RequestBody CreateOrderRequest req) {
        String storage = System.getenv("ORDER_STORAGE_DIR");
        return new OrderResponse();
    }

    @GetMapping("/{id}")
    public OrderResponse getOrder(@PathVariable String id) {
        return new OrderResponse();
    }
}

class CreateOrderRequest {
    private String customerId;
    private String currency;
    private List<OrderItemDTO> items;
}
